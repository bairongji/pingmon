package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ================= config backup / restore (folders, tests, users, kv). History data not included. =================

const backupApp = "pingmon-backup"

type bkFolder struct {
	ID         int64           `json:"id"`
	ParentID   *int64          `json:"parent_id"`
	Name       string          `json:"name"`
	Sort       int             `json:"sort"`
	Paused     bool            `json:"paused"`
	MaintUntil *time.Time      `json:"maint_until"`
	Settings   json.RawMessage `json:"settings"`
}
type bkTest struct {
	ID          int64           `json:"id"`
	FolderID    int64           `json:"folder_id"`
	Name        string          `json:"name"`
	Type        string          `json:"type"`
	Target      string          `json:"target"`
	AssetTag    string          `json:"asset_tag"`
	Project     string          `json:"project"`
	Brand       string          `json:"brand"`
	Opts        json.RawMessage `json:"opts"`
	Settings    json.RawMessage `json:"settings"`
	Paused      bool            `json:"paused"`
	MaintUntil  *time.Time      `json:"maint_until"`
	Status      string          `json:"status"`
	StatusSince time.Time       `json:"status_since"`
	LastMsg     string          `json:"last_msg"`
	CreatedAt   time.Time       `json:"created_at"`
}
type bkUser struct {
	ID       int64     `json:"id"`
	Username string    `json:"username"`
	PwHash   string    `json:"pw_hash"`
	Role     string    `json:"role"`
	Note     string    `json:"note"`
	Created  time.Time `json:"created"`
}
type Backup struct {
	App        string                     `json:"app"`
	Version    int                        `json:"version"`
	ExportedAt time.Time                  `json:"exported_at"`
	ExportedBy string                     `json:"exported_by"`
	Counts     map[string]int             `json:"counts"`
	Folders    []bkFolder                 `json:"folders"`
	Tests      []bkTest                   `json:"tests"`
	Users      []bkUser                   `json:"users"`
	KV         map[string]json.RawMessage `json:"kv"`
}

func backupDir() string { return filepath.Join(env("DATA_DIR", "/data"), "backups") }

func (a *API) buildBackup(ctx context.Context, by string) (*Backup, error) {
	b := &Backup{App: backupApp, Version: 1, ExportedAt: time.Now(), ExportedBy: by, KV: map[string]json.RawMessage{}}
	rows, err := a.db.Query(ctx, `SELECT id,parent_id,name,sort,paused,maint_until,settings FROM folders ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f bkFolder
		if err := rows.Scan(&f.ID, &f.ParentID, &f.Name, &f.Sort, &f.Paused, &f.MaintUntil, &f.Settings); err != nil {
			rows.Close()
			return nil, err
		}
		b.Folders = append(b.Folders, f)
	}
	rows.Close()
	rows, err = a.db.Query(ctx, `SELECT id,folder_id,name,type,target,asset_tag,project,brand,opts,settings,paused,maint_until,status,status_since,last_msg,created_at FROM tests ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var t bkTest
		if err := rows.Scan(&t.ID, &t.FolderID, &t.Name, &t.Type, &t.Target, &t.AssetTag, &t.Project, &t.Brand, &t.Opts, &t.Settings, &t.Paused, &t.MaintUntil, &t.Status, &t.StatusSince, &t.LastMsg, &t.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		b.Tests = append(b.Tests, t)
	}
	rows.Close()
	rows, err = a.db.Query(ctx, `SELECT id,username,pw_hash,role,note,created FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var u bkUser
		if err := rows.Scan(&u.ID, &u.Username, &u.PwHash, &u.Role, &u.Note, &u.Created); err != nil {
			rows.Close()
			return nil, err
		}
		b.Users = append(b.Users, u)
	}
	rows.Close()
	rows, err = a.db.Query(ctx, `SELECT k,v FROM kv ORDER BY k`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k string
		var v json.RawMessage
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return nil, err
		}
		b.KV[k] = v
	}
	rows.Close()
	b.Counts = map[string]int{"folders": len(b.Folders), "tests": len(b.Tests), "users": len(b.Users)}
	return b, nil
}

func (b *Backup) validate() error {
	if b.App != backupApp {
		return errors.New("这不是 PingMon 的备份文件")
	}
	if b.Version != 1 {
		return fmt.Errorf("备份文件版本 %d 不支持", b.Version)
	}
	roots := 0
	fid := map[int64]bool{}
	for _, f := range b.Folders {
		fid[f.ID] = true
		if f.ParentID == nil {
			roots++
		}
	}
	if roots != 1 {
		return errors.New("备份文件损坏：根文件夹数量不对")
	}
	for _, f := range b.Folders {
		if f.ParentID != nil && !fid[*f.ParentID] {
			return fmt.Errorf("备份文件损坏：文件夹「%s」的上级不存在", f.Name)
		}
	}
	for _, t := range b.Tests {
		if !fid[t.FolderID] {
			return fmt.Errorf("备份文件损坏：监控点「%s」的文件夹不存在", t.Name)
		}
	}
	admin := false
	for _, u := range b.Users {
		if u.Role == "admin" {
			admin = true
		}
	}
	if !admin {
		return errors.New("备份里没有管理员账号，恢复后将无法登录，已拒绝")
	}
	return nil
}

func nz(j json.RawMessage) json.RawMessage {
	if len(j) == 0 || string(j) == "null" {
		return json.RawMessage("{}")
	}
	return j
}

func (a *API) restoreBackup(ctx context.Context, b *Backup) error {
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// keep sessions of accounts that are identical (same id + username + password) in the backup
	keep := []int64{}
	cur := map[int64]string{}
	if rows, err := tx.Query(ctx, `SELECT id, username || '|' || pw_hash FROM users`); err == nil {
		for rows.Next() {
			var id int64
			var k string
			if rows.Scan(&id, &k) == nil {
				cur[id] = k
			}
		}
		rows.Close()
	}
	for _, u := range b.Users {
		if cur[u.ID] == u.Username+"|"+u.PwHash {
			keep = append(keep, u.ID)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE NOT (user_id = ANY($1))`, keep); err != nil {
		return err
	}
	// history is keyed by test id. If an id in the backup is new here, or now means a different
	// type/target, the history stored under that id belongs to another monitor: remove it.
	oldTests := map[int64]string{}
	if rows, err := tx.Query(ctx, `SELECT id, type || '|' || target FROM tests`); err == nil {
		for rows.Next() {
			var id int64
			var k string
			if rows.Scan(&id, &k) == nil {
				oldTests[id] = k
			}
		}
		rows.Close()
	}
	var stale []int64
	for _, t := range b.Tests {
		if oldTests[t.ID] != t.Type+"|"+t.Target {
			stale = append(stale, t.ID)
		}
	}
	if len(stale) > 0 {
		for _, q := range []string{`DELETE FROM status_log WHERE test_id = ANY($1)`, `DELETE FROM stats_5m WHERE test_id = ANY($1)`, `DELETE FROM stats_1h WHERE test_id = ANY($1)`} {
			if _, err := tx.Exec(ctx, q, stale); err != nil {
				return err
			}
		}
	}
	for _, q := range []string{`DELETE FROM tests`, `DELETE FROM folders`, `DELETE FROM users`, `DELETE FROM kv`} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return err
		}
	}
	// parents before children
	fs := append([]bkFolder(nil), b.Folders...)
	done := map[int64]bool{}
	for len(fs) > 0 {
		var rest []bkFolder
		for _, f := range fs {
			if f.ParentID != nil && !done[*f.ParentID] {
				rest = append(rest, f)
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO folders(id,parent_id,name,sort,paused,maint_until,settings) VALUES($1,$2,$3,$4,$5,$6,$7)`,
				f.ID, f.ParentID, f.Name, f.Sort, f.Paused, f.MaintUntil, nz(f.Settings)); err != nil {
				return fmt.Errorf("文件夹「%s」：%w", f.Name, err)
			}
			done[f.ID] = true
		}
		if len(rest) == len(fs) {
			return errors.New("备份文件损坏：文件夹层级有循环")
		}
		fs = rest
	}
	for _, t := range b.Tests {
		st := t.Status
		if st != "up" && st != "down" && st != "paused" {
			st = "up"
		}
		if t.StatusSince.IsZero() {
			t.StatusSince = time.Now()
		}
		if t.CreatedAt.IsZero() {
			t.CreatedAt = time.Now()
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tests(id,folder_id,name,type,target,asset_tag,project,brand,opts,settings,paused,maint_until,status,status_since,last_msg,created_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
			t.ID, t.FolderID, t.Name, t.Type, t.Target, t.AssetTag, t.Project, t.Brand, nz(t.Opts), nz(t.Settings), t.Paused, t.MaintUntil, st, t.StatusSince, t.LastMsg, t.CreatedAt); err != nil {
			return fmt.Errorf("监控点「%s」：%w", t.Name, err)
		}
	}
	for _, u := range b.Users {
		if u.Created.IsZero() {
			u.Created = time.Now()
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users(id,username,pw_hash,role,note,created) VALUES($1,$2,$3,$4,$5,$6)`, u.ID, u.Username, u.PwHash, u.Role, u.Note, u.Created); err != nil {
			return fmt.Errorf("账号「%s」：%w", u.Username, err)
		}
	}
	for k, v := range b.KV {
		if _, err := tx.Exec(ctx, `INSERT INTO kv(k,v) VALUES($1,$2)`, k, v); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`SELECT setval(pg_get_serial_sequence('folders','id'), GREATEST((SELECT COALESCE(MAX(id),0) FROM folders),1))`,
		`SELECT setval(pg_get_serial_sequence('tests','id'), GREATEST((SELECT COALESCE(MAX(id),0) FROM tests),1))`,
		`SELECT setval(pg_get_serial_sequence('users','id'), GREATEST((SELECT COALESCE(MAX(id),0) FROM users),1))`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func backupName(tag string) string {
	return "pingmon-backup-" + time.Now().Format("20060102-150405") + tag + ".json"
}

func (a *API) saveBackupFile(ctx context.Context, by, tag string) (string, error) {
	b, err := a.buildBackup(ctx, by)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(backupDir(), 0700); err != nil {
		return "", err
	}
	name := backupName(tag)
	data, _ := json.MarshalIndent(b, "", " ")
	if err := os.WriteFile(filepath.Join(backupDir(), name), data, 0600); err != nil {
		return "", err
	}
	return name, nil
}

// auto backup daily at 03:00 local, keep newest 14 auto backups
func (a *API) backupLoop(ctx context.Context) {
	for {
		now := time.Now()
		next := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, now.Location())
		if !next.After(now) {
			next = next.Add(24 * time.Hour)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		if name, err := a.saveBackupFile(ctx, "自动", "-auto"); err != nil {
			log.Printf("auto backup: %v", err)
		} else {
			log.Printf("auto backup saved: %s", name)
		}
		a.pruneBackups("-auto.json", 14)
		a.pruneBackups("-before-restore.json", 10)
	}
}

func (a *API) pruneBackups(suffix string, keep int) {
	es, _ := os.ReadDir(backupDir())
	var ns []string
	for _, e := range es {
		if strings.HasSuffix(e.Name(), suffix) {
			ns = append(ns, e.Name())
		}
	}
	sort.Strings(ns)
	for i := 0; i < len(ns)-keep; i++ {
		os.Remove(filepath.Join(backupDir(), ns[i]))
	}
}

func validBackupName(n string) bool {
	return strings.HasPrefix(n, "pingmon-backup-") && strings.HasSuffix(n, ".json") && !strings.ContainsAny(n, "/\\") && !strings.Contains(n, "..")
}

// GET /api/backup  -> download fresh backup
func (a *API) backupDownload(w http.ResponseWriter, r *http.Request) {
	b, err := a.buildBackup(r.Context(), sessOf(r).User)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+backupName("")+`"`)
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	enc.Encode(b)
}

// GET /api/backups -> list server-side backups
func (a *API) backupList(w http.ResponseWriter, r *http.Request) {
	es, _ := os.ReadDir(backupDir())
	type item struct {
		Name string    `json:"name"`
		Size int64     `json:"size"`
		Time time.Time `json:"time"`
		Kind string    `json:"kind"`
	}
	out := []item{}
	for _, e := range es {
		if !validBackupName(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		k := "手动"
		if strings.HasSuffix(e.Name(), "-auto.json") {
			k = "每日自动"
		} else if strings.HasSuffix(e.Name(), "-before-restore.json") {
			k = "恢复前自动"
		}
		out = append(out, item{e.Name(), fi.Size(), fi.ModTime(), k})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	writeJSON(w, 200, out)
}

// POST /api/backups -> save a backup on server now
func (a *API) backupSaveNow(w http.ResponseWriter, r *http.Request) {
	name, err := a.saveBackupFile(r.Context(), sessOf(r).User, "")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"name": name})
}

// GET /api/backups/{name} -> download a stored backup
func (a *API) backupGetFile(w http.ResponseWriter, r *http.Request) {
	n := r.PathValue("name")
	if !validBackupName(n) {
		fail(w, 400, "文件名不对")
		return
	}
	data, err := os.ReadFile(filepath.Join(backupDir(), n))
	if err != nil {
		fail(w, 404, "找不到这个备份")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+n+`"`)
	w.Write(data)
}

// POST /api/restore  body = backup json (uploaded file) | POST /api/restore?name=xxx (stored backup)
// ?dry=1 only validates and returns counts
func (a *API) restore(w http.ResponseWriter, r *http.Request) {
	var b Backup
	if n := r.URL.Query().Get("name"); n != "" {
		if !validBackupName(n) {
			fail(w, 400, "文件名不对")
			return
		}
		data, err := os.ReadFile(filepath.Join(backupDir(), n))
		if err != nil {
			fail(w, 404, "找不到这个备份")
			return
		}
		if json.Unmarshal(data, &b) != nil {
			fail(w, 400, "备份文件格式错误")
			return
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 100<<20)
		if json.NewDecoder(r.Body).Decode(&b) != nil {
			fail(w, 400, "备份文件格式错误（不是有效的 JSON）")
			return
		}
	}
	if err := b.validate(); err != nil {
		fail(w, 400, err.Error())
		return
	}
	info := map[string]any{"folders": len(b.Folders), "tests": len(b.Tests), "users": len(b.Users), "exported_at": b.ExportedAt, "exported_by": b.ExportedBy}
	if r.URL.Query().Get("dry") == "1" {
		writeJSON(w, 200, info)
		return
	}
	pre, err := a.saveBackupFile(r.Context(), sessOf(r).User, "-before-restore")
	if err != nil {
		fail(w, 500, "恢复前自动备份失败，已停止："+err.Error())
		return
	}
	a.e.frozen.Store(true) // pause probing/persisting while the config is replaced
	if err := a.restoreBackup(r.Context(), &b); err != nil {
		a.e.frozen.Store(false)
		fail(w, 500, "恢复失败，原配置未改动："+err.Error())
		return
	}
	log.Printf("config restored by %s (%d folders, %d tests, %d users); previous config saved as %s; restarting", sessOf(r).User, len(b.Folders), len(b.Tests), len(b.Users), pre)
	a.e.Freeze() // don't let the old in-memory state overwrite the restored config before exit
	info["pre_backup"] = pre
	info["restarting"] = true
	writeJSON(w, 200, info)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() { time.Sleep(800 * time.Millisecond); os.Exit(0) }() // container restarts (restart: unless-stopped) and reloads everything
}
