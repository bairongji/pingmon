package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type API struct {
	e     *Engine
	db    *pgxpool.Pool
	auth  *Auth
	hub   *Hub
	cfg   *ConfigStore
	alert *AlertMgr
	ntp   *NTPMgr
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 20<<20)
	return json.NewDecoder(r.Body).Decode(v)
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

// sameOriginWrite rejects state-changing requests a foreign web page could make with the user's
// cookie: anything the browser marks as cross-site, and any body that is not JSON (HTML forms can
// only send form/text bodies). Body-less requests from the UI send no Content-Type and pass.
func sameOriginWrite(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return true
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		fail(w, 403, "拒绝跨站请求")
		return false
	}
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "application/json") {
		fail(w, 415, "请求体必须是 JSON")
		return false
	}
	return true
}

func (a *API) Handler(static fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", func(w http.ResponseWriter, r *http.Request) {
		if sameOriginWrite(w, r) {
			a.login(w, r)
		}
	})
	mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, r *http.Request) {
		if sameOriginWrite(w, r) {
			a.logout(w, r)
		}
	})

	p := http.NewServeMux()
	p.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		s := sessOf(r)
		writeJSON(w, 200, map[string]string{"user": s.User, "role": s.Role, "version": Version, "build": buildTime()})
	})
	p.HandleFunc("GET /api/users", a.listUsers)
	p.HandleFunc("POST /api/users", a.createUser)
	p.HandleFunc("PUT /api/users/{id}", a.updateUser)
	p.HandleFunc("DELETE /api/users/{id}", a.deleteUser)
	p.HandleFunc("POST /api/password", a.changePassword)
	p.HandleFunc("GET /api/folders", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, a.e.folderList()) })
	p.HandleFunc("POST /api/folders", a.createFolder)
	p.HandleFunc("PUT /api/folders/{id}", a.updateFolder)
	p.HandleFunc("DELETE /api/folders/{id}", a.deleteFolder)
	p.HandleFunc("GET /api/tests", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, a.e.testViews()) })
	p.HandleFunc("POST /api/tests", a.createTest)
	p.HandleFunc("PUT /api/tests/{id}", a.updateTest)
	p.HandleFunc("GET /api/tests/{id}/history", a.history)
	p.HandleFunc("GET /api/tests/{id}/days", a.days)
	p.HandleFunc("POST /api/tests/batch", a.batch)
	p.HandleFunc("POST /api/import", a.importCSV)
	p.HandleFunc("GET /api/export", a.exportCSV)
	p.HandleFunc("GET /api/import-template", a.importTemplateCSV)
	p.HandleFunc("GET /api/host", a.hostStatus)
	p.HandleFunc("PUT /api/monitor", a.setMonitor)
	p.HandleFunc("GET /api/storage", a.storage)
	p.HandleFunc("PUT /api/sys", a.saveSysSettings)
	p.HandleFunc("POST /api/storage/cleanup", a.cleanupNow)
	p.HandleFunc("GET /api/logs", a.logs)
	p.HandleFunc("GET /api/alerts", a.alertsList)
	p.HandleFunc("GET /api/report", a.report)
	p.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, a.cfg.Get()) })
	p.HandleFunc("PUT /api/config", a.saveConfig)
	p.HandleFunc("POST /api/config/test-webhook", a.testWebhook)
	p.HandleFunc("POST /api/config/test-anchors", a.testAnchors)
	p.HandleFunc("GET /api/stats", a.stats)
	p.HandleFunc("GET /api/backup", a.backupDownload)
	p.HandleFunc("GET /api/backups", a.backupList)
	p.HandleFunc("POST /api/backups", a.backupSaveNow)
	p.HandleFunc("GET /api/backups/{name}", a.backupGetFile)
	p.HandleFunc("POST /api/restore", a.restore)
	p.HandleFunc("GET /api/ntp", a.ntpStatus)
	p.HandleFunc("PUT /api/ntp", a.ntpSave)
	p.HandleFunc("POST /api/ntp/check", a.ntpCheckNow)
	p.HandleFunc("GET /api/time", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]int64{"now": time.Now().UnixMilli()})
	})
	p.HandleFunc("GET /api/events", a.events)
	mux.Handle("/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := a.auth.Check(r)
		if s == nil {
			fail(w, 401, "未登录")
			return
		}
		if !sameOriginWrite(w, r) {
			return
		}
		if !s.Admin() {
			ro := r.Method == http.MethodGet && r.URL.Path != "/api/config" && r.URL.Path != "/api/users" && !strings.HasPrefix(r.URL.Path, "/api/backup")
			if !ro && !(r.Method == http.MethodPost && r.URL.Path == "/api/password") {
				fail(w, 403, "只读账号不能修改，请用管理员账号操作")
				return
			}
		}
		p.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessKey{}, s)))
	}))
	mux.Handle("/", newStaticSite(static))
	return gzipAPI(mux)
}

// ---------------- auth ----------------

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	var in struct{ Username, Password string }
	if readJSON(r, &in) != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	tok, err := a.auth.Login(r.Context(), clientIP(r), in.Username, in.Password)
	if err != nil {
		fail(w, 401, err.Error())
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 30 * 86400})
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	a.auth.Logout(r)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

func (a *API) changePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Old string `json:"old"`
		New string `json:"new"`
	}
	if readJSON(r, &in) != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	if err := a.auth.ChangePassword(r.Context(), sessOf(r), in.Old, in.New); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

// ---------------- folders ----------------

type folderIn struct {
	ParentID   *int64     `json:"parent_id"`
	Name       string     `json:"name"`
	Sort       int        `json:"sort"`
	Paused     bool       `json:"paused"`
	MaintUntil *time.Time `json:"maint_until"`
	Settings   Settings   `json:"settings"`
}

func (a *API) reload() { a.hub.Send("reload", []byte(`{}`)) }

func (a *API) createFolder(w http.ResponseWriter, r *http.Request) {
	var in folderIn
	if readJSON(r, &in) != nil || strings.TrimSpace(in.Name) == "" {
		fail(w, 400, "名称不能为空")
		return
	}
	e := a.e
	if in.ParentID == nil {
		in.ParentID = &e.rootID
	}
	e.mu.Lock()
	_, ok := e.folders[*in.ParentID]
	e.mu.Unlock()
	if !ok {
		fail(w, 400, "上级文件夹不存在")
		return
	}
	f, err := a.insertFolder(r.Context(), *in.ParentID, strings.TrimSpace(in.Name), in.Settings)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	a.reload()
	writeJSON(w, 200, f)
}

func (a *API) insertFolder(ctx context.Context, parent int64, name string, s Settings) (*Folder, error) {
	f := &Folder{ParentID: &parent, Name: name, Settings: s}
	if err := a.db.QueryRow(ctx, `INSERT INTO folders(parent_id,name,settings) VALUES($1,$2,$3) RETURNING id`, parent, name, s).Scan(&f.ID); err != nil {
		return nil, err
	}
	a.e.mu.Lock()
	a.e.folders[f.ID] = f
	a.e.recalcLocked()
	cp := *f
	a.e.mu.Unlock()
	return &cp, nil
}

func (a *API) updateFolder(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	var in folderIn
	if readJSON(r, &in) != nil || strings.TrimSpace(in.Name) == "" {
		fail(w, 400, "名称不能为空")
		return
	}
	e := a.e
	e.mu.Lock()
	f := e.folders[id]
	if f == nil {
		e.mu.Unlock()
		fail(w, 404, "文件夹不存在")
		return
	}
	if f.ParentID == nil {
		in.ParentID = nil
	} else {
		if in.ParentID == nil {
			in.ParentID = f.ParentID
		}
		if e.subtreeLocked(id)[*in.ParentID] || e.folders[*in.ParentID] == nil {
			e.mu.Unlock()
			fail(w, 400, "不能移动到自身或其子文件夹下")
			return
		}
	}
	e.mu.Unlock()
	if _, err := a.db.Exec(r.Context(), `UPDATE folders SET parent_id=$2,name=$3,sort=$4,paused=$5,maint_until=$6,settings=$7 WHERE id=$1`,
		id, in.ParentID, strings.TrimSpace(in.Name), in.Sort, in.Paused, in.MaintUntil, in.Settings); err != nil {
		fail(w, 500, err.Error())
		return
	}
	e.mu.Lock()
	f.ParentID, f.Name, f.Sort, f.Paused, f.MaintUntil, f.Settings = in.ParentID, strings.TrimSpace(in.Name), in.Sort, in.Paused, in.MaintUntil, in.Settings
	e.recalcLocked()
	cp := *f
	e.mu.Unlock()
	a.reload()
	writeJSON(w, 200, cp)
}

func (a *API) deleteFolder(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	e := a.e
	if id == e.rootID {
		fail(w, 400, "根文件夹不能删除")
		return
	}
	if _, err := a.db.Exec(r.Context(), `DELETE FROM folders WHERE id=$1`, id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	e.mu.Lock()
	sub := e.subtreeLocked(id)
	for fid := range sub {
		delete(e.folders, fid)
	}
	for tid, t := range e.tests {
		if sub[t.FolderID] {
			delete(e.tests, tid)
		}
	}
	e.recalcLocked()
	e.mu.Unlock()
	a.reload()
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

// ---------------- tests ----------------

type testIn struct {
	FolderID   int64      `json:"folder_id"`
	Name       string     `json:"name"`
	Type       string     `json:"type"`
	Target     string     `json:"target"`
	AssetTag   string     `json:"asset_tag"`
	Project    string     `json:"project"`
	Brand      string     `json:"brand"`
	Opts       TestOpts   `json:"opts"`
	Settings   Settings   `json:"settings"`
	Paused     bool       `json:"paused"`
	MaintUntil *time.Time `json:"maint_until"`
}

func normalizeTest(in *testIn) error {
	in.Type = strings.ToLower(strings.TrimSpace(in.Type))
	in.Target = strings.TrimSpace(in.Target)
	in.Name = strings.TrimSpace(in.Name)
	in.AssetTag = strings.TrimSpace(in.AssetTag)
	in.Project = strings.TrimSpace(in.Project)
	in.Brand = strings.TrimSpace(in.Brand)
	if in.Target == "" {
		return errors.New("目标不能为空")
	}
	if in.Type == "" {
		in.Type = guessType(in.Target)
	}
	switch in.Type {
	case "icmp", "ping":
		in.Type = "icmp"
		if strings.ContainsAny(in.Target, "/: ") {
			return fmt.Errorf("ICMP 目标应为 IP 或主机名: %s", in.Target)
		}
	case "tcp":
		h, p, err := splitHostPortLoose(in.Target)
		if err != nil {
			return fmt.Errorf("TCP 目标应为 主机:端口: %s", in.Target)
		}
		in.Target = h + ":" + p
	case "http", "https":
		in.Type = "http"
		if !strings.HasPrefix(in.Target, "http://") && !strings.HasPrefix(in.Target, "https://") {
			in.Target = "http://" + in.Target
		}
		if u, err := url.Parse(in.Target); err != nil || u.Host == "" {
			return fmt.Errorf("URL 无效: %s", in.Target)
		}
	default:
		return fmt.Errorf("类型只能是 icmp / tcp / http: %s", in.Type)
	}
	if in.Name == "" {
		in.Name = in.Target
	}
	return nil
}

func splitHostPortLoose(s string) (string, string, error) {
	i := strings.LastIndex(s, ":")
	if i <= 0 || i == len(s)-1 {
		return "", "", errors.New("bad")
	}
	port, err := strconv.Atoi(s[i+1:])
	if err != nil || port < 1 || port > 65535 {
		return "", "", errors.New("bad port")
	}
	return s[:i], strconv.Itoa(port), nil
}

func guessType(t string) string {
	if strings.HasPrefix(t, "http://") || strings.HasPrefix(t, "https://") {
		return "http"
	}
	if _, _, err := splitHostPortLoose(t); err == nil {
		return "tcp"
	}
	return "icmp"
}

func (a *API) createTest(w http.ResponseWriter, r *http.Request) {
	var in testIn
	if err := readJSON(r, &in); err != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	if err := normalizeTest(&in); err != nil {
		fail(w, 400, err.Error())
		return
	}
	ids, err := a.insertTests(r.Context(), []testIn{in})
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.reload()
	writeJSON(w, 200, map[string]int64{"id": ids[0]})
}

func (a *API) insertTests(ctx context.Context, ins []testIn) ([]int64, error) {
	e := a.e
	e.mu.Lock()
	for _, in := range ins {
		if e.folders[in.FolderID] == nil {
			e.mu.Unlock()
			return nil, errors.New("文件夹不存在")
		}
	}
	e.mu.Unlock()
	ids := make([]int64, 0, len(ins))
	for start := 0; start < len(ins); start += 1000 {
		end := start + 1000
		if end > len(ins) {
			end = len(ins)
		}
		b := &pgx.Batch{}
		for _, in := range ins[start:end] {
			b.Queue(`INSERT INTO tests(folder_id,name,type,target,opts,settings,paused,maint_until,asset_tag,project,brand,status) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'up') RETURNING id`,
				in.FolderID, in.Name, in.Type, in.Target, in.Opts, in.Settings, in.Paused, in.MaintUntil, in.AssetTag, in.Project, in.Brand)
		}
		br := a.db.SendBatch(ctx, b)
		for range ins[start:end] {
			var id int64
			if err := br.QueryRow().Scan(&id); err != nil {
				br.Close()
				return ids, err
			}
			ids = append(ids, id)
		}
		br.Close()
	}
	now := time.Now()
	e.mu.Lock()
	for i, in := range ins {
		t := &Test{ID: ids[i], FolderID: in.FolderID, Name: in.Name, Type: in.Type, Target: in.Target, AssetTag: in.AssetTag, Project: in.Project, Brand: in.Brand, Opts: in.Opts,
			Settings: in.Settings, Paused: in.Paused, MaintUntil: in.MaintUntil, Status: "up", Since: now, Msg: "等待首次检测"}
		e.initRuntime(t, now)
		e.tests[t.ID] = t
	}
	e.recalcLocked()
	e.mu.Unlock()
	return ids, nil
}

func (a *API) updateTest(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	var in testIn
	if err := readJSON(r, &in); err != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	if err := normalizeTest(&in); err != nil {
		fail(w, 400, err.Error())
		return
	}
	e := a.e
	e.mu.Lock()
	t := e.tests[id]
	okF := e.folders[in.FolderID] != nil
	e.mu.Unlock()
	if t == nil || !okF {
		fail(w, 404, "测试或文件夹不存在")
		return
	}
	if _, err := a.db.Exec(r.Context(), `UPDATE tests SET folder_id=$2,name=$3,type=$4,target=$5,opts=$6,settings=$7,paused=$8,maint_until=$9,asset_tag=$10,project=$11,brand=$12 WHERE id=$1`,
		id, in.FolderID, in.Name, in.Type, in.Target, in.Opts, in.Settings, in.Paused, in.MaintUntil, in.AssetTag, in.Project, in.Brand); err != nil {
		fail(w, 500, err.Error())
		return
	}
	e.mu.Lock()
	changedProbe := t.Type != in.Type || t.Target != in.Target
	t.FolderID, t.Name, t.Type, t.Target, t.Opts, t.Settings, t.Paused, t.MaintUntil, t.AssetTag, t.Project, t.Brand = in.FolderID, in.Name, in.Type, in.Target, in.Opts, in.Settings, in.Paused, in.MaintUntil, in.AssetTag, in.Project, in.Brand
	if changedProbe {
		t.fails = 0
		t.next = time.Now()
	}
	e.recalcLocked()
	e.mu.Unlock()
	a.reload()
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

func (a *API) history(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	e := a.e
	e.mu.Lock()
	t := e.tests[id]
	if t == nil {
		e.mu.Unlock()
		fail(w, 404, "不存在")
		return
	}
	samples := make([]sample, 0, len(t.ring))
	if len(t.ring) == ringLen {
		samples = append(samples, t.ring[t.ringPos:]...)
		samples = append(samples, t.ring[:t.ringPos]...)
	} else {
		samples = append(samples, t.ring...)
	}
	buckets := append([]bucket{}, t.hist...)
	if t.cur.Total > 0 {
		buckets = append(buckets, t.cur)
	}
	view := t.view()
	eff := t.eff
	path := ""
	if f := e.folders[t.FolderID]; f != nil {
		path = f.Path
	}
	e.mu.Unlock()
	type S struct {
		T  int64 `json:"t"`
		Ms int32 `json:"ms"`
	}
	type B struct {
		T     int64   `json:"t"`
		Avg   float64 `json:"avg"`
		Max   int32   `json:"max"`
		Up    float64 `json:"up"`
		Total int32   `json:"total"`
	}
	ss := make([]S, len(samples))
	for i, s := range samples {
		ss[i] = S{s.T, s.Ms}
	}
	bs := make([]B, len(buckets))
	for i, b := range buckets {
		avg := 0.0
		if b.Ok > 0 {
			avg = float64(b.Sum) / float64(b.Ok)
		}
		bs[i] = B{b.T * 1000, avg, b.Max, float64(b.Ok) * 100 / float64(b.Total), b.Total}
	}
	rows, err := a.db.Query(r.Context(), `SELECT ts,old_status,new_status,reply_ms,msg FROM status_log WHERE test_id=$1 ORDER BY ts DESC LIMIT 50`, id)
	var logs []map[string]any
	if err == nil {
		for rows.Next() {
			var ts time.Time
			var o, n, m string
			var ms int
			rows.Scan(&ts, &o, &n, &ms, &m)
			logs = append(logs, map[string]any{"ts": ts, "old": o, "new": n, "ms": ms, "msg": m})
		}
		rows.Close()
	}
	writeJSON(w, 200, map[string]any{"test": view, "eff": eff, "path": path, "samples": ss, "buckets": bs, "logs": logs})
}

type batchIn struct {
	IDs      []int64         `json:"ids"`
	Action   string          `json:"action"`
	FolderID int64           `json:"folder_id"`
	Patch    json.RawMessage `json:"patch"` // settings patch; null value => inherit
	Until    *time.Time      `json:"until"`
	Project  string          `json:"project"`
	Brand    string          `json:"brand"`
}

func (a *API) batch(w http.ResponseWriter, r *http.Request) {
	var in batchIn
	if err := readJSON(r, &in); err != nil || len(in.IDs) == 0 {
		fail(w, 400, "请选择测试")
		return
	}
	e := a.e
	ctx := r.Context()
	var err error
	switch in.Action {
	case "delete":
		_, err = a.db.Exec(ctx, `DELETE FROM tests WHERE id = ANY($1)`, in.IDs)
		if err == nil {
			e.mu.Lock()
			for _, id := range in.IDs {
				delete(e.tests, id)
			}
			e.mu.Unlock()
		}
	case "move":
		e.mu.Lock()
		okF := e.folders[in.FolderID] != nil
		e.mu.Unlock()
		if !okF {
			fail(w, 400, "目标文件夹不存在")
			return
		}
		_, err = a.db.Exec(ctx, `UPDATE tests SET folder_id=$2 WHERE id = ANY($1)`, in.IDs, in.FolderID)
		if err == nil {
			e.mu.Lock()
			for _, id := range in.IDs {
				if t := e.tests[id]; t != nil {
					t.FolderID = in.FolderID
				}
			}
			e.recalcLocked()
			e.mu.Unlock()
		}
	case "brand":
		bv := strings.TrimSpace(in.Brand)
		_, err = a.db.Exec(ctx, `UPDATE tests SET brand=$2 WHERE id = ANY($1)`, in.IDs, bv)
		if err == nil {
			e.mu.Lock()
			for _, id := range in.IDs {
				if t := e.tests[id]; t != nil {
					t.Brand = bv
				}
			}
			e.mu.Unlock()
		}
	case "project":
		pj := strings.TrimSpace(in.Project)
		_, err = a.db.Exec(ctx, `UPDATE tests SET project=$2 WHERE id = ANY($1)`, in.IDs, pj)
		if err == nil {
			e.mu.Lock()
			for _, id := range in.IDs {
				if t := e.tests[id]; t != nil {
					t.Project = pj
				}
			}
			e.mu.Unlock()
		}
	case "pause", "resume":
		p := in.Action == "pause"
		_, err = a.db.Exec(ctx, `UPDATE tests SET paused=$2 WHERE id = ANY($1)`, in.IDs, p)
		if err == nil {
			e.mu.Lock()
			for _, id := range in.IDs {
				if t := e.tests[id]; t != nil {
					t.Paused = p
					if !p {
						t.MaintUntil = nil
					}
				}
			}
			if !p {
				a.db.Exec(ctx, `UPDATE tests SET maint_until=NULL WHERE id = ANY($1)`, in.IDs)
			}
			e.recalcLocked()
			e.mu.Unlock()
		}
	case "maint":
		_, err = a.db.Exec(ctx, `UPDATE tests SET maint_until=$2 WHERE id = ANY($1)`, in.IDs, in.Until)
		if err == nil {
			e.mu.Lock()
			for _, id := range in.IDs {
				if t := e.tests[id]; t != nil {
					t.MaintUntil = in.Until
				}
			}
			e.recalcLocked()
			e.mu.Unlock()
		}
	case "check":
		e.mu.Lock()
		now := time.Now()
		for _, id := range in.IDs {
			if t := e.tests[id]; t != nil {
				t.next = now
			}
		}
		e.mu.Unlock()
	case "set":
		var patch map[string]json.RawMessage
		if err := json.Unmarshal(in.Patch, &patch); err != nil || len(patch) == 0 {
			fail(w, 400, "没有要修改的设置")
			return
		}
		e.mu.Lock()
		type upd struct {
			id int64
			s  Settings
		}
		var ups []upd
		for _, id := range in.IDs {
			t := e.tests[id]
			if t == nil {
				continue
			}
			cur := map[string]json.RawMessage{}
			b, _ := json.Marshal(t.Settings)
			json.Unmarshal(b, &cur)
			for k, v := range patch {
				if string(v) == "null" {
					delete(cur, k)
				} else {
					cur[k] = v
				}
			}
			b, _ = json.Marshal(cur)
			var ns Settings
			json.Unmarshal(b, &ns)
			ups = append(ups, upd{id, ns})
		}
		e.mu.Unlock()
		bt := &pgx.Batch{}
		for _, u := range ups {
			bt.Queue(`UPDATE tests SET settings=$2 WHERE id=$1`, u.id, u.s)
		}
		err = a.db.SendBatch(ctx, bt).Close()
		if err == nil {
			e.mu.Lock()
			for _, u := range ups {
				if t := e.tests[u.id]; t != nil {
					t.Settings = u.s
				}
			}
			e.recalcLocked()
			e.mu.Unlock()
		}
	default:
		fail(w, 400, "未知操作")
		return
	}
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if in.Action != "check" {
		a.reload()
	}
	writeJSON(w, 200, map[string]any{"ok": 1, "count": len(in.IDs)})
}

// ---------------- logs / alerts / report ----------------

func parseTime(s string, def time.Time) time.Time {
	if s == "" {
		return def
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04", s, time.Local); err == nil {
		return t
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t
	}
	return def
}

func (a *API) folderIDs(r *http.Request) []int64 {
	fid, _ := strconv.ParseInt(r.URL.Query().Get("folder"), 10, 64)
	if fid == 0 {
		return nil
	}
	a.e.mu.Lock()
	defer a.e.mu.Unlock()
	var ids []int64
	for id := range a.e.subtreeLocked(fid) {
		ids = append(ids, id)
	}
	return ids
}

func (a *API) logs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 2000 {
		limit = 200
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	from := parseTime(q.Get("from"), time.Now().Add(-7*24*time.Hour))
	to := parseTime(q.Get("to"), time.Now().Add(time.Hour))
	where := []string{"ts >= $1", "ts < $2"}
	args := []any{from, to}
	if fids := a.folderIDs(r); fids != nil {
		args = append(args, fids)
		where = append(where, fmt.Sprintf("folder_id = ANY($%d)", len(args)))
	}
	if s := q.Get("status"); s != "" {
		args = append(args, s)
		where = append(where, fmt.Sprintf("new_status = $%d", len(args)))
	}
	if tid := q.Get("test"); tid != "" {
		args = append(args, tid)
		where = append(where, fmt.Sprintf("test_id = $%d::bigint", len(args)))
	}
	if s := strings.TrimSpace(q.Get("q")); s != "" {
		args = append(args, "%"+s+"%")
		where = append(where, fmt.Sprintf("(test_name ILIKE $%d OR target ILIKE $%d OR msg ILIKE $%d)", len(args), len(args), len(args)))
	}
	sqlWhere := strings.Join(where, " AND ")
	var total int
	a.db.QueryRow(r.Context(), "SELECT count(*) FROM status_log WHERE "+sqlWhere, args...).Scan(&total)
	args = append(args, limit, offset)
	rows, err := a.db.Query(r.Context(), fmt.Sprintf("SELECT id,ts,test_id,test_name,target,folder_id,old_status,new_status,reply_ms,msg FROM status_log WHERE %s ORDER BY ts DESC, id DESC LIMIT $%d OFFSET $%d", sqlWhere, len(args)-1, len(args)), args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, tid int64
		var fid *int64
		var ts time.Time
		var name, target, o, n, m string
		var ms int
		rows.Scan(&id, &ts, &tid, &name, &target, &fid, &o, &n, &ms, &m)
		path := ""
		if fid != nil {
			path = a.e.folderPath(*fid)
		}
		out = append(out, map[string]any{"id": id, "ts": ts, "test_id": tid, "test_name": name, "target": target, "folder": path, "old": o, "new": n, "ms": ms, "msg": m})
	}
	writeJSON(w, 200, map[string]any{"total": total, "rows": out})
}

func (a *API) alertsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	s := "%" + strings.TrimSpace(q.Get("q")) + "%"
	var total int
	a.db.QueryRow(r.Context(), `SELECT count(*) FROM alerts WHERE title ILIKE $1 OR body ILIKE $1`, s).Scan(&total)
	rows, err := a.db.Query(r.Context(), `SELECT id,ts,COALESCE(folder_id,0),folder_path,kind,title,body,count,delivery,err FROM alerts WHERE title ILIKE $1 OR body ILIKE $1 ORDER BY ts DESC, id DESC LIMIT $2 OFFSET $3`, s, limit, offset)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []AlertRecord{}
	for rows.Next() {
		var x AlertRecord
		rows.Scan(&x.ID, &x.TS, &x.FolderID, &x.FolderPath, &x.Kind, &x.Title, &x.Body, &x.Count, &x.Delivery, &x.Err)
		out = append(out, x)
	}
	writeJSON(w, 200, map[string]any{"total": total, "rows": out})
}

func (a *API) report(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from := parseTime(q.Get("from"), time.Now().Add(-24*time.Hour))
	to := parseTime(q.Get("to"), time.Now())
	e := a.e
	fid, _ := strconv.ParseInt(q.Get("folder"), 10, 64)
	if fid == 0 {
		fid = e.rootID
	}
	type row struct {
		ID       int64   `json:"id"`
		Name     string  `json:"name"`
		Type     string  `json:"type"`
		Target   string  `json:"target"`
		Folder   string  `json:"folder"`
		Status   string  `json:"status"`
		Uptime   float64 `json:"uptime"`
		Checks   int64   `json:"checks"`
		AvgMs    float64 `json:"avg_ms"`
		MaxMs    int     `json:"max_ms"`
		Outages  int     `json:"outages"`
		DownSecs float64 `json:"down_secs"`
	}
	e.mu.Lock()
	sub := e.subtreeLocked(fid)
	rowsMap := map[int64]*row{}
	var ids []int64
	for _, t := range e.tests {
		if sub[t.FolderID] {
			rr := &row{ID: t.ID, Name: t.Name, Type: t.Type, Target: t.Target, Status: t.Status, Uptime: -1}
			if f := e.folders[t.FolderID]; f != nil {
				rr.Folder = f.Path
			}
			// include current partial bucket from memory
			if t.cur.Total > 0 && time.Unix(t.cur.T, 0).Before(to) && time.Unix(t.cur.T+bucketSec, 0).After(from) {
				rr.Checks = int64(t.cur.Total)
				rr.AvgMs = float64(t.cur.Sum) // temp: sum
				rr.Uptime = float64(t.cur.Ok) // temp: ok
				rr.MaxMs = int(t.cur.Max)
			} else {
				rr.Uptime = 0
			}
			rowsMap[t.ID] = rr
			ids = append(ids, t.ID)
		}
	}
	// pending (not yet flushed) buckets
	for k, b := range e.pendingStats {
		if rr := rowsMap[k[0]]; rr != nil && time.Unix(b.T, 0).Before(to) && time.Unix(b.T+bucketSec, 0).After(from) {
			rr.Checks += int64(b.Total)
			rr.AvgMs += float64(b.Sum)
			rr.Uptime += float64(b.Ok)
			if int(b.Max) > rr.MaxMs {
				rr.MaxMs = int(b.Max)
			}
		}
	}
	e.mu.Unlock()
	ctx := r.Context()
	// $2/$3 need explicit casts: in "$2 - interval" PostgreSQL would otherwise infer $2 as interval
	rows, err := a.db.Query(ctx, `SELECT test_id, sum(ok)::bigint, sum(total)::bigint, sum(sum_ms)::bigint, max(max_ms) FROM (SELECT test_id, ok, total, sum_ms, max_ms FROM stats_5m WHERE test_id = ANY($1) AND bucket >= $2::timestamptz - interval '5 minutes' AND bucket < $3::timestamptz UNION ALL SELECT test_id, ok, total, sum_ms, max_ms FROM stats_1h WHERE test_id = ANY($1) AND bucket >= $2::timestamptz - interval '1 hour' AND bucket < $3::timestamptz) x GROUP BY test_id`, ids, from, to)
	if err != nil {
		log.Printf("report stats: %v", err)
	} else {
		for rows.Next() {
			var id, ok, tot, sum int64
			var mx int
			if err := rows.Scan(&id, &ok, &tot, &sum, &mx); err != nil {
				log.Printf("report stats scan: %v", err)
				continue
			}
			if rr := rowsMap[id]; rr != nil {
				rr.Checks += tot
				rr.AvgMs += float64(sum)
				rr.Uptime += float64(ok)
				if mx > rr.MaxMs {
					rr.MaxMs = mx
				}
			}
		}
		rows.Close()
	}
	for _, rr := range rowsMap {
		ok := rr.Uptime
		if ok > 0 {
			rr.AvgMs = rr.AvgMs / ok
		} else {
			rr.AvgMs = 0
		}
		if rr.Checks > 0 {
			rr.Uptime = ok * 100 / float64(rr.Checks)
		} else {
			rr.Uptime = -1
		}
	}
	rows, err = a.db.Query(ctx, `WITH l AS (
		SELECT test_id, ts, new_status, lead(ts) OVER (PARTITION BY test_id ORDER BY ts) AS nts
		FROM status_log WHERE test_id = ANY($1) AND ts < $3)
		SELECT test_id, count(*) FILTER (WHERE ts >= $2),
		  COALESCE(sum(EXTRACT(EPOCH FROM (LEAST(COALESCE(nts, now()), $3) - GREATEST(ts, $2)))), 0)
		FROM l WHERE new_status='down' AND COALESCE(nts, now()) > $2 GROUP BY test_id`, ids, from, to)
	if err != nil {
		log.Printf("report outages: %v", err)
	} else {
		for rows.Next() {
			var id int64
			var n int
			var secs float64
			rows.Scan(&id, &n, &secs)
			if rr := rowsMap[id]; rr != nil {
				rr.Outages = n
				rr.DownSecs = secs
			}
		}
		rows.Close()
	}
	out := make([]*row, 0, len(rowsMap))
	for _, rr := range rowsMap {
		out = append(out, rr)
	}
	writeJSON(w, 200, map[string]any{"from": from, "to": to, "rows": out})
}

// ---------------- config / stats / events ----------------

func (a *API) saveConfig(w http.ResponseWriter, r *http.Request) {
	var c Config
	if err := readJSON(r, &c); err != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	if err := a.cfg.Save(r.Context(), c); err != nil {
		code := 500
		var ie *inputError
		if errors.As(err, &ie) {
			code = 400
		}
		fail(w, code, err.Error())
		return
	}
	writeJSON(w, 200, a.cfg.Get())
}

func (a *API) testWebhook(w http.ResponseWriter, r *http.Request) {
	var c Config
	if err := readJSON(r, &c); err != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	px, err := normProxy(c.WebhookProxy)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	c.WebhookProxy = px
	if err := sendWebhook(c, c.TitlePrefix+" 测试消息", "这是一条来自 PingMon 的测试告警。\n时间："+time.Now().Format("2006-01-02 15:04:05"), "test", "", 1); err != nil {
		fail(w, 400, "发送失败："+err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"ok": "1"})
}

// testAnchors pings the anchors in the request body (the form's current values, saved or not).
func (a *API) testAnchors(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Anchors []string `json:"self_anchors"`
	}
	if err := readJSON(r, &in); err != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	an, err := normAnchors(in.Anchors)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if a.e.pinger == nil {
		fail(w, 400, "ICMP 不可用（没有原始套接字权限）")
		return
	}
	writeJSON(w, 200, a.alert.pingAnchors(anchorIPs(Config{SelfAnchors: an})))
}

func (a *API) stats(w http.ResponseWriter, r *http.Request) {
	e := a.e
	e.lastRates.Lock()
	cps := e.lastRates.checksPerSec
	e.lastRates.Unlock()
	e.mu.Lock()
	n := len(e.tests)
	e.mu.Unlock()
	out := map[string]any{"tests": n, "checks_per_sec": cps, "checks_total": e.checks.Load(),
		"sse_clients": a.hub.Count(), "goroutines": runtime.NumGoroutine(), "started_at": e.startedAt,
		"tcp_inflight": len(e.tcpSem), "http_inflight": len(e.httpSem)}
	if e.pinger != nil {
		out["icmp_sent"] = e.pinger.Sent.Load()
		out["icmp_recv"] = e.pinger.Recv.Load()
		out["icmp_lost"] = e.pinger.Lost.Load()
		out["icmp_pending"] = e.pinger.Pending()
	} else {
		out["icmp_error"] = "原始套接字不可用"
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	out["mem_mb"] = ms.Alloc / 1024 / 1024
	writeJSON(w, 200, out)
}

func (a *API) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		fail(w, 500, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	c := a.hub.Add()
	defer a.hub.Remove(c)
	fmt.Fprint(w, "retry: 3000\nevent: hello\ndata: {}\n\n")
	fl.Flush()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m, ok := <-c:
			if !ok {
				return
			}
			w.Write(m)
			fl.Flush()
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		}
	}
}

type sessKey struct{}

func sessOf(r *http.Request) *Sess {
	s, _ := r.Context().Value(sessKey{}).(*Sess)
	if s == nil {
		return &Sess{}
	}
	return s
}

// ---------------- users ----------------

func (a *API) listUsers(w http.ResponseWriter, r *http.Request) {
	u, err := a.auth.ListUsers(r.Context())
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, u)
}

func (a *API) createUser(w http.ResponseWriter, r *http.Request) {
	var in struct{ Username, Password, Role, Note string }
	if readJSON(r, &in) != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	if err := a.auth.CreateUser(r.Context(), strings.TrimSpace(in.Username), in.Password, in.Role, strings.TrimSpace(in.Note)); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (a *API) updateUser(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string  `json:"password"`
		Role     string  `json:"role"`
		Note     *string `json:"note"`
	}
	if readJSON(r, &in) != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	if err := a.auth.UpdateUser(r.Context(), int(pathID(r)), in.Password, in.Role, in.Note); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (a *API) deleteUser(w http.ResponseWriter, r *http.Request) {
	if err := a.auth.DeleteUser(r.Context(), sessOf(r), int(pathID(r))); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// days: per-day availability for the status-page style bar strip (Asia/Shanghai days)
func (a *API) days(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	n := 90
	if v, err := strconv.Atoi(r.URL.Query().Get("n")); err == nil && v > 0 && v <= 365 {
		n = v
	}
	ctx := r.Context()
	rows, err := a.db.Query(ctx, `
WITH s AS (
  SELECT bucket, ok, total FROM stats_5m WHERE test_id=$1 AND bucket >= now() - make_interval(days => $2)
  UNION ALL
  SELECT bucket, ok, total FROM stats_1h WHERE test_id=$1 AND bucket >= now() - make_interval(days => $2)
    AND bucket < COALESCE((SELECT min(bucket) FROM stats_5m WHERE test_id=$1), 'infinity')
), d AS (
  SELECT to_char(bucket AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD') AS day, sum(ok)::bigint ok, sum(total)::bigint total FROM s GROUP BY 1
), l AS (
  SELECT to_char(ts AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD') AS day, count(*) downs FROM status_log
  WHERE test_id=$1 AND new_status='down' AND ts >= now() - make_interval(days => $2) GROUP BY 1
)
SELECT COALESCE(d.day,l.day), COALESCE(d.ok,0), COALESCE(d.total,0), COALESCE(l.downs,0) FROM d FULL JOIN l ON d.day=l.day ORDER BY 1`, id, n)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var day string
		var ok, total, downs int64
		if err := rows.Scan(&day, &ok, &total, &downs); err != nil {
			continue
		}
		out = append(out, map[string]any{"day": day, "ok": ok, "total": total, "downs": downs})
	}
	writeJSON(w, 200, map[string]any{"days": out, "n": n})
}
