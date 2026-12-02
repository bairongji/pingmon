package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

const cookieName = "pm_session"

type Sess struct {
	Exp  time.Time
	UID  int
	User string
	Role string // admin | viewer
}

func (s *Sess) Admin() bool { return s != nil && s.Role == "admin" }

type Auth struct {
	db    *pgxpool.Pool
	mu    sync.Mutex
	cache map[string]Sess
	fails map[string][]time.Time
}

func NewAuth(db *pgxpool.Pool) *Auth {
	return &Auth{db: db, cache: map[string]Sess{}, fails: map[string][]time.Time{}}
}

func (a *Auth) dropUserCache(uid int) {
	a.mu.Lock()
	for k, v := range a.cache {
		if v.UID == uid {
			delete(a.cache, k)
		}
	}
	a.mu.Unlock()
}

func randomPassword(n int) string {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, n)
	for i := range b {
		x, _ := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		b[i] = chars[x.Int64()]
	}
	return string(b)
}

func setPassword(ctx context.Context, db *pgxpool.Pool, user, pw string) error {
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	var id int
	err = db.QueryRow(ctx, `INSERT INTO users(username,pw_hash) VALUES($1,$2) ON CONFLICT(username) DO UPDATE SET pw_hash=excluded.pw_hash RETURNING id`, user, string(h)).Scan(&id)
	if err == nil {
		db.Exec(ctx, `DELETE FROM sessions WHERE user_id=$1`, id)
	}
	return err
}

// ensureAdmin creates admin with a random password on first start and writes it to dataDir.
func ensureAdmin(ctx context.Context, db *pgxpool.Pool, dataDir string) {
	var n int
	db.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n)
	if n > 0 {
		return
	}
	pw := os.Getenv("ADMIN_PASSWORD")
	if pw == "" {
		pw = randomPassword(16)
	}
	if err := setPassword(ctx, db, "admin", pw); err != nil {
		log.Fatalf("create admin: %v", err)
	}
	writePwFile(dataDir, pw)
	log.Printf("admin account created; initial password saved to %s", filepath.Join(dataDir, "initial-admin-password.txt"))
}

func writePwFile(dataDir, pw string) {
	os.MkdirAll(dataDir, 0700)
	p := filepath.Join(dataDir, "initial-admin-password.txt")
	os.WriteFile(p, []byte(fmt.Sprintf("用户名: admin\n密码: %s\n(登录后请在 设置 > 修改密码 中修改；修改后本文件不再有效，可删除)\n", pw)), 0600)
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// dummyHash is compared against when the user does not exist, so a wrong username takes as long
// as a wrong password and cannot be told apart by timing.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("pingmon-no-such-user"), bcrypt.DefaultCost)

const (
	loginMaxFails = 8
	loginWindow   = 10 * time.Minute
)

func (a *Auth) Login(ctx context.Context, ip, user, pw string) (string, error) {
	// Count this attempt as a failure up front (under the lock), so parallel requests cannot all
	// pass the limit check at once; it is taken back if the login succeeds.
	a.mu.Lock()
	now := time.Now()
	var recent []time.Time
	for _, t := range a.fails[ip] {
		if now.Sub(t) < loginWindow {
			recent = append(recent, t)
		}
	}
	if len(recent) >= loginMaxFails {
		a.fails[ip] = recent
		a.mu.Unlock()
		return "", fmt.Errorf("失败次数过多，请 10 分钟后再试")
	}
	a.fails[ip] = append(recent, now)
	if len(a.fails) > 10000 { // forget IPs with no recent failures
		for k, v := range a.fails {
			if len(v) == 0 || now.Sub(v[len(v)-1]) >= loginWindow {
				delete(a.fails, k)
			}
		}
	}
	a.mu.Unlock()
	var id int
	var hash, role string
	err := a.db.QueryRow(ctx, `SELECT id,pw_hash,role FROM users WHERE username=$1`, user).Scan(&id, &hash, &role)
	if err == nil {
		err = bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw))
	} else {
		bcrypt.CompareHashAndPassword(dummyHash, []byte(pw))
	}
	if err != nil {
		return "", fmt.Errorf("用户名或密码错误")
	}
	a.mu.Lock()
	delete(a.fails, ip) // successful login clears the counter for this IP
	a.mu.Unlock()
	b := make([]byte, 32)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	exp := time.Now().Add(30 * 24 * time.Hour)
	if _, err := a.db.Exec(ctx, `INSERT INTO sessions(token,user_id,expires) VALUES($1,$2,$3)`, tok, id, exp); err != nil {
		return "", err
	}
	a.mu.Lock()
	a.cache[tok] = Sess{Exp: exp, UID: id, User: user, Role: role}
	a.mu.Unlock()
	return tok, nil
}

func (a *Auth) Check(r *http.Request) *Sess {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	a.mu.Lock()
	s, ok := a.cache[c.Value]
	a.mu.Unlock()
	if ok {
		if time.Now().Before(s.Exp) {
			return &s
		}
		return nil
	}
	err = a.db.QueryRow(r.Context(), `SELECT s.expires,u.id,u.username,u.role FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token=$1`, c.Value).Scan(&s.Exp, &s.UID, &s.User, &s.Role)
	if err != nil || time.Now().After(s.Exp) {
		return nil
	}
	a.mu.Lock()
	a.cache[c.Value] = s
	a.mu.Unlock()
	return &s
}

func (a *Auth) Logout(r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		a.db.Exec(r.Context(), `DELETE FROM sessions WHERE token=$1`, c.Value)
		a.mu.Lock()
		delete(a.cache, c.Value)
		a.mu.Unlock()
	}
}

func (a *Auth) ChangePassword(ctx context.Context, me *Sess, oldPw, newPw string) error {
	var hash string
	if err := a.db.QueryRow(ctx, `SELECT pw_hash FROM users WHERE id=$1`, me.UID).Scan(&hash); err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(oldPw)) != nil {
		return fmt.Errorf("原密码不正确")
	}
	if len(newPw) < 8 {
		return fmt.Errorf("新密码至少 8 位")
	}
	if err := setPassword(ctx, a.db, me.User, newPw); err != nil {
		return err
	}
	a.dropUserCache(me.UID)
	return nil
}

// ---------- user management (admin only) ----------

type UserRow struct {
	ID       int       `json:"id"`
	Username string    `json:"username"`
	Role     string    `json:"role"`
	Note     string    `json:"note"`
	Created  time.Time `json:"created"`
}

var userNameRe = regexp.MustCompile(`^[A-Za-z0-9_.@-]{2,32}$`)

func (a *Auth) ListUsers(ctx context.Context) ([]UserRow, error) {
	rows, err := a.db.Query(ctx, `SELECT id,username,role,note,created FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserRow{}
	for rows.Next() {
		var u UserRow
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.Note, &u.Created); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

func validRole(r string) bool { return r == "admin" || r == "viewer" }

func (a *Auth) CreateUser(ctx context.Context, user, pw, role, note string) error {
	if !userNameRe.MatchString(user) {
		return fmt.Errorf("用户名 2–32 位，只能用字母、数字和 _ . @ -")
	}
	if !validRole(role) {
		return fmt.Errorf("角色不正确")
	}
	if len(pw) < 8 {
		return fmt.Errorf("密码至少 8 位")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = a.db.Exec(ctx, `INSERT INTO users(username,pw_hash,role,note) VALUES($1,$2,$3,$4)`, user, string(h), role, note)
	if err != nil && strings.Contains(err.Error(), "duplicate") {
		return fmt.Errorf("用户名已存在")
	}
	return err
}

func (a *Auth) adminCount(ctx context.Context) int {
	var n int
	a.db.QueryRow(ctx, `SELECT count(*) FROM users WHERE role='admin'`).Scan(&n)
	return n
}

func (a *Auth) UpdateUser(ctx context.Context, id int, pw, role string, note *string) error {
	var cur string
	if err := a.db.QueryRow(ctx, `SELECT role FROM users WHERE id=$1`, id).Scan(&cur); err != nil {
		return fmt.Errorf("用户不存在")
	}
	if role != "" && role != cur {
		if !validRole(role) {
			return fmt.Errorf("角色不正确")
		}
		if cur == "admin" && a.adminCount(ctx) <= 1 {
			return fmt.Errorf("至少要保留一个管理员")
		}
		a.db.Exec(ctx, `UPDATE users SET role=$1 WHERE id=$2`, role, id)
		a.db.Exec(ctx, `DELETE FROM sessions WHERE user_id=$1`, id)
	}
	if note != nil {
		a.db.Exec(ctx, `UPDATE users SET note=$1 WHERE id=$2`, *note, id)
	}
	if pw != "" {
		if len(pw) < 8 {
			return fmt.Errorf("密码至少 8 位")
		}
		h, _ := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		a.db.Exec(ctx, `UPDATE users SET pw_hash=$1 WHERE id=$2`, string(h), id)
		a.db.Exec(ctx, `DELETE FROM sessions WHERE user_id=$1`, id)
	}
	a.dropUserCache(id)
	return nil
}

func (a *Auth) DeleteUser(ctx context.Context, me *Sess, id int) error {
	if id == me.UID {
		return fmt.Errorf("不能删除自己")
	}
	var cur string
	if err := a.db.QueryRow(ctx, `SELECT role FROM users WHERE id=$1`, id).Scan(&cur); err != nil {
		return fmt.Errorf("用户不存在")
	}
	if cur == "admin" && a.adminCount(ctx) <= 1 {
		return fmt.Errorf("至少要保留一个管理员")
	}
	a.db.Exec(ctx, `DELETE FROM sessions WHERE user_id=$1`, id)
	a.db.Exec(ctx, `DELETE FROM users WHERE id=$1`, id)
	a.dropUserCache(id)
	return nil
}
