package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ================= global monitor switch + retention settings (kv) =================

type SysSettings struct {
	MonitorEnabled bool       `json:"monitor_enabled"`
	DisabledAt     *time.Time `json:"disabled_at"`
	DisabledBy     string     `json:"disabled_by"`
	LogDays        int        `json:"log_days"`    // status_log
	DetailDays     int        `json:"detail_days"` // stats_5m (5-minute detail), older rolled up to hourly
	HourlyDays     int        `json:"hourly_days"` // stats_1h
	AlertDays      int        `json:"alert_days"`  // alerts
	HostCPU        int        `json:"host_cpu"`    // alert thresholds, percent
	HostMem        int        `json:"host_mem"`
	HostDisk       int        `json:"host_disk"`
}

func defaultSys() SysSettings {
	return SysSettings{MonitorEnabled: true, LogDays: 180, DetailDays: 7, HourlyDays: 365, AlertDays: 180, HostCPU: 90, HostMem: 90, HostDisk: 90}
}

type SysStore struct {
	mu sync.RWMutex
	s  SysSettings
}

func (e *Engine) loadSys(ctx context.Context) {
	s := defaultSys()
	var raw []byte
	if err := e.db.QueryRow(ctx, `SELECT v FROM kv WHERE k='sys'`).Scan(&raw); err == nil {
		json.Unmarshal(raw, &s)
	}
	e.sys.mu.Lock()
	e.sys.s = s
	e.sys.mu.Unlock()
}

func (e *Engine) Sys() SysSettings {
	e.sys.mu.RLock()
	defer e.sys.mu.RUnlock()
	return e.sys.s
}

func (e *Engine) saveSys(ctx context.Context, s SysSettings) error {
	clamp := func(v *int, lo, hi int) {
		if *v < lo {
			*v = lo
		}
		if *v > hi {
			*v = hi
		}
	}
	clamp(&s.LogDays, 1, 3650)
	clamp(&s.DetailDays, 1, 90)
	clamp(&s.HourlyDays, 7, 3650)
	clamp(&s.AlertDays, 1, 3650)
	clamp(&s.HostCPU, 10, 100)
	clamp(&s.HostMem, 10, 100)
	clamp(&s.HostDisk, 10, 100)
	b, _ := json.Marshal(s)
	if _, err := e.db.Exec(ctx, `INSERT INTO kv(k,v) VALUES('sys',$1) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, b); err != nil {
		return err
	}
	e.sys.mu.Lock()
	e.sys.s = s
	e.sys.mu.Unlock()
	return nil
}

func (e *Engine) monitorOn() bool { return e.Sys().MonitorEnabled }

// ================= storage: cleanup, rollup, vacuum =================

// rollupOld moves 5-minute buckets older than DetailDays into hourly buckets.
func (e *Engine) rollupOld(ctx context.Context) (int64, error) {
	d := e.Sys().DetailDays
	cut := fmt.Sprintf("date_trunc('hour', now() - interval '%d days')", d)
	tx, err := e.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO stats_1h(test_id,bucket,ok,total,sum_ms,max_ms)
		SELECT test_id, date_trunc('hour',bucket), sum(ok), sum(total), sum(sum_ms), max(max_ms) FROM stats_5m WHERE bucket < `+cut+`
		GROUP BY 1,2
		ON CONFLICT (test_id,bucket) DO UPDATE SET ok=stats_1h.ok+excluded.ok, total=stats_1h.total+excluded.total,
		sum_ms=stats_1h.sum_ms+excluded.sum_ms, max_ms=GREATEST(stats_1h.max_ms, excluded.max_ms)`); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM stats_5m WHERE bucket < `+cut)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), tx.Commit(ctx)
}

type cleanupResult struct {
	RolledUp    int64   `json:"rolled_up"`
	DelLog      int64   `json:"del_log"`
	DelHourly   int64   `json:"del_hourly"`
	DelAlerts   int64   `json:"del_alerts"`
	DelOrphans  int64   `json:"del_orphans"`
	DelSessions int64   `json:"del_sessions"`
	FreedBytes  int64   `json:"freed_bytes"`
	Seconds     float64 `json:"seconds"`
}

func (e *Engine) runCleanup(ctx context.Context, full bool) (cleanupResult, error) {
	t0 := time.Now()
	var r cleanupResult
	before := e.dbSize(ctx)
	s := e.Sys()
	var err error
	if r.RolledUp, err = e.rollupOld(ctx); err != nil {
		return r, err
	}
	ex := func(q string) int64 {
		tag, err := e.db.Exec(ctx, q)
		if err != nil {
			log.Printf("cleanup: %v", err)
			return 0
		}
		return tag.RowsAffected()
	}
	r.DelLog = ex(fmt.Sprintf(`DELETE FROM status_log WHERE ts < now() - interval '%d days'`, s.LogDays))
	r.DelHourly = ex(fmt.Sprintf(`DELETE FROM stats_1h WHERE bucket < now() - interval '%d days'`, s.HourlyDays))
	r.DelAlerts = ex(fmt.Sprintf(`DELETE FROM alerts WHERE ts < now() - interval '%d days'`, s.AlertDays))
	r.DelSessions = ex(`DELETE FROM sessions WHERE expires < now()`)
	// data of tests that no longer exist
	r.DelOrphans = ex(`DELETE FROM stats_5m s WHERE NOT EXISTS (SELECT 1 FROM tests t WHERE t.id=s.test_id)`) +
		ex(`DELETE FROM stats_1h s WHERE NOT EXISTS (SELECT 1 FROM tests t WHERE t.id=s.test_id)`) +
		ex(`DELETE FROM status_log s WHERE NOT EXISTS (SELECT 1 FROM tests t WHERE t.id=s.test_id)`)
	for _, t := range []string{"stats_5m", "stats_1h", "status_log", "alerts", "sessions"} {
		if full {
			ex("VACUUM (FULL, ANALYZE) " + t)
		} else {
			ex("VACUUM (ANALYZE) " + t)
		}
	}
	r.FreedBytes = before - e.dbSize(ctx)
	r.Seconds = time.Since(t0).Seconds()
	return r, nil
}

func (e *Engine) dbSize(ctx context.Context) int64 {
	var n int64
	e.db.QueryRow(ctx, `SELECT pg_database_size(current_database())`).Scan(&n)
	return n
}

type tableInfo struct {
	Name    string     `json:"name"`
	Label   string     `json:"label"`
	Rows    int64      `json:"rows"`
	Bytes   int64      `json:"bytes"`
	Oldest  *time.Time `json:"oldest"`
	Per24h  int64      `json:"per_24h"`
	Keep    int        `json:"keep_days"`
	KeepKey string     `json:"keep_key"`
}

func (e *Engine) storageInfo(ctx context.Context) map[string]any {
	s := e.Sys()
	defs := []struct {
		name, label, tcol, key string
		keep                   int
	}{
		{"stats_5m", "5 分钟明细统计（报表/曲线）", "bucket", "detail_days", s.DetailDays},
		{"stats_1h", "1 小时汇总统计（长期报表）", "bucket", "hourly_days", s.HourlyDays},
		{"status_log", "状态变化日志", "ts", "log_days", s.LogDays},
		{"alerts", "告警记录", "ts", "alert_days", s.AlertDays},
		{"tests", "测试配置", "", "", 0},
		{"folders", "文件夹配置", "", "", 0},
		{"sessions", "登录会话", "", "", 30},
	}
	var out []tableInfo
	for _, d := range defs {
		ti := tableInfo{Name: d.name, Label: d.label, Keep: d.keep, KeepKey: d.key}
		e.db.QueryRow(ctx, `SELECT pg_total_relation_size($1::regclass), GREATEST(reltuples,0)::bigint FROM pg_class WHERE oid=$1::regclass`, d.name).Scan(&ti.Bytes, &ti.Rows)
		if d.tcol != "" {
			e.db.QueryRow(ctx, `SELECT min(`+d.tcol+`) FROM `+d.name).Scan(&ti.Oldest)
			e.db.QueryRow(ctx, `SELECT count(*) FROM `+d.name+` WHERE `+d.tcol+` > now() - interval '24 hours'`).Scan(&ti.Per24h)
		}
		if ti.Rows < 10000 { // reltuples is an estimate; small tables: exact count
			e.db.QueryRow(ctx, `SELECT count(*) FROM `+d.name).Scan(&ti.Rows)
		}
		out = append(out, ti)
	}
	total := e.dbSize(ctx)
	// growth estimate: bytes per row * rows per day, steady state
	var perDay, steady float64
	for _, t := range out {
		if t.Rows > 0 && t.Per24h > 0 {
			bpr := float64(t.Bytes) / float64(t.Rows)
			daily := float64(t.Per24h)
			if t.Name == "stats_1h" {
				daily = 0
			}
			if t.Name == "stats_5m" { // steady rate: every active test writes one row per 5 minutes
				e.mu.Lock()
				act := 0
				for _, x := range e.tests {
					if x.Status != "paused" {
						act++
					}
				}
				e.mu.Unlock()
				daily = float64(act) * 288
			}
			perDay += bpr * daily
			if t.Name == "stats_5m" {
				steady += bpr * daily * float64(s.DetailDays)
				// rolled up to hourly: 1/12 of rows
				steady += bpr * daily / 12 * float64(s.HourlyDays)
			} else if t.Keep > 0 {
				steady += bpr * daily * float64(t.Keep)
			}
		}
	}
	res := map[string]any{"tables": out, "db_bytes": total, "per_day_bytes": int64(perDay), "steady_bytes": int64(steady), "settings": s}
	var st syscall.Statfs_t
	if syscall.Statfs(env("DATA_DIR", "/data"), &st) == nil {
		res["disk_total"] = int64(st.Blocks) * int64(st.Bsize)
		res["disk_free"] = int64(st.Bavail) * int64(st.Bsize)
	}
	return res
}

// ================= host metrics (from /proc; app runs with network_mode: host) =================

type HostPoint struct {
	T     int64   `json:"t"` // unix ms
	CPU   float64 `json:"cpu"`
	Mem   float64 `json:"mem"`
	Disk  float64 `json:"disk"`
	RxBps float64 `json:"rx"`
	TxBps float64 `json:"tx"`
	Load1 float64 `json:"load1"`
}

type HostInfo struct {
	HostPoint
	Cores     int      `json:"cores"`
	MemTotal  int64    `json:"mem_total"`
	MemUsed   int64    `json:"mem_used"`
	SwapTotal int64    `json:"swap_total"`
	SwapUsed  int64    `json:"swap_used"`
	DiskTotal int64    `json:"disk_total"`
	DiskUsed  int64    `json:"disk_used"`
	Load5     float64  `json:"load5"`
	Load15    float64  `json:"load15"`
	Uptime    int64    `json:"uptime"`
	AppRSS    int64    `json:"app_rss"`
	AppMemMB  uint64   `json:"app_heap_mb"`
	Goroutine int      `json:"goroutines"`
	DBBytes   int64    `json:"db_bytes"`
	Hostname  string   `json:"hostname"`
	Alerts    []string `json:"alerts"`
}

type HostMon struct {
	mu      sync.Mutex
	cur     HostInfo
	ring    []HostPoint
	prevCPU [2]uint64
	prevNet [2]uint64
	prevT   time.Time
	over    map[string]int       // consecutive samples above threshold
	alerted map[string]time.Time // last alert time
	dbBytes int64
}

const hostRingLen = 720 // 1h at 5s

func readCPU() (idle, total uint64) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if sc.Scan() {
		fs := strings.Fields(sc.Text())
		for i, v := range fs[1:] {
			n, _ := strconv.ParseUint(v, 10, 64)
			if i >= 8 { // guest columns are already included in user/nice
				break
			}
			total += n
			if i == 3 || i == 4 {
				idle += n
			}
		}
	}
	return
}

func readMem() map[string]int64 {
	m := map[string]int64{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fs := strings.Fields(v)
		if len(fs) > 0 {
			n, _ := strconv.ParseInt(fs[0], 10, 64)
			m[k] = n * 1024
		}
	}
	return m
}

func readNet() (rx, tx uint64) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "lo" || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "virbr") {
			continue
		}
		fs := strings.Fields(rest)
		if len(fs) >= 9 {
			r, _ := strconv.ParseUint(fs[0], 10, 64)
			t, _ := strconv.ParseUint(fs[8], 10, 64)
			rx += r
			tx += t
		}
	}
	return
}

func readRSS() int64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "VmRSS:") {
			fs := strings.Fields(l)
			if len(fs) >= 2 {
				n, _ := strconv.ParseInt(fs[1], 10, 64)
				return n * 1024
			}
		}
	}
	return 0
}

func (h *HostMon) sample(e *Engine) {
	now := time.Now()
	idle, total := readCPU()
	rx, tx := readNet()
	mem := readMem()
	var hi HostInfo
	hi.T = now.UnixMilli()
	hi.Cores = runtime.NumCPU()
	h.mu.Lock()
	dt := now.Sub(h.prevT).Seconds()
	if !h.prevT.IsZero() && total > h.prevCPU[1] {
		dTot := float64(total - h.prevCPU[1])
		dIdle := float64(idle - h.prevCPU[0])
		hi.CPU = round1(100 * (1 - dIdle/dTot))
	}
	if !h.prevT.IsZero() && dt > 0 && rx >= h.prevNet[0] && tx >= h.prevNet[1] {
		hi.RxBps = float64(rx-h.prevNet[0]) * 8 / dt
		hi.TxBps = float64(tx-h.prevNet[1]) * 8 / dt
	}
	h.prevCPU = [2]uint64{idle, total}
	h.prevNet = [2]uint64{rx, tx}
	h.prevT = now
	h.mu.Unlock()

	hi.MemTotal = mem["MemTotal"]
	if hi.MemTotal > 0 {
		hi.MemUsed = hi.MemTotal - mem["MemAvailable"]
		hi.Mem = round1(100 * float64(hi.MemUsed) / float64(hi.MemTotal))
	}
	hi.SwapTotal = mem["SwapTotal"]
	hi.SwapUsed = mem["SwapTotal"] - mem["SwapFree"]
	var st syscall.Statfs_t
	if syscall.Statfs(env("DATA_DIR", "/data"), &st) == nil {
		hi.DiskTotal = int64(st.Blocks) * int64(st.Bsize)
		hi.DiskUsed = hi.DiskTotal - int64(st.Bfree)*int64(st.Bsize)
		if hi.DiskTotal > 0 {
			hi.Disk = round1(100 * float64(hi.DiskUsed) / float64(hi.DiskTotal))
		}
	}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		fs := strings.Fields(string(b))
		if len(fs) >= 3 {
			hi.Load1, _ = strconv.ParseFloat(fs[0], 64)
			hi.Load5, _ = strconv.ParseFloat(fs[1], 64)
			hi.Load15, _ = strconv.ParseFloat(fs[2], 64)
		}
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		f, _ := strconv.ParseFloat(strings.Fields(string(b))[0], 64)
		hi.Uptime = int64(f)
	}
	hi.AppRSS = readRSS()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	hi.AppMemMB = ms.Alloc / 1024 / 1024
	hi.Goroutine = runtime.NumGoroutine()
	if b, err := os.ReadFile("/etc/hostname"); err == nil {
		hi.Hostname = strings.TrimSpace(string(b))
	}
	if hn, err := os.Hostname(); err == nil && hi.Hostname == "" {
		hi.Hostname = hn
	}

	// thresholds: CPU/mem must stay high for 1 minute (12 samples); disk immediately
	s := e.Sys()
	checks := []struct {
		k     string
		v     float64
		lim   int
		need  int
		label string
	}{
		{"cpu", hi.CPU, s.HostCPU, 12, "CPU"},
		{"mem", hi.Mem, s.HostMem, 12, "内存"},
		{"disk", hi.Disk, s.HostDisk, 1, "硬盘"},
	}
	var fire []string
	h.mu.Lock()
	if h.over == nil {
		h.over = map[string]int{}
		h.alerted = map[string]time.Time{}
	}
	for _, c := range checks {
		if c.v >= float64(c.lim) {
			h.over[c.k]++
			hi.Alerts = append(hi.Alerts, c.k)
			if h.over[c.k] >= c.need && now.Sub(h.alerted[c.k]) > 30*time.Minute {
				h.alerted[c.k] = now
				fire = append(fire, fmt.Sprintf("%s 使用率 %.1f%%（阈值 %d%%）", c.label, c.v, c.lim))
			}
		} else {
			h.over[c.k] = 0
		}
	}
	hi.DBBytes = h.dbBytes
	h.cur = hi
	h.ring = append(h.ring, hi.HostPoint)
	if len(h.ring) > hostRingLen {
		h.ring = h.ring[len(h.ring)-hostRingLen:]
	}
	h.mu.Unlock()
	if len(fire) > 0 && e.alerts != nil {
		e.alerts.hostAlert(hi.Hostname, fire)
	}
	b, _ := json.Marshal(hi)
	e.hub.Send("host", b)
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

func (e *Engine) hostLoop(ctx context.Context) {
	e.host.dbBytes = e.dbSize(ctx)
	e.host.sample(e)
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	dbt := time.NewTicker(time.Minute)
	defer dbt.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.host.sample(e)
		case <-dbt.C:
			n := e.dbSize(ctx)
			e.host.mu.Lock()
			e.host.dbBytes = n
			e.host.mu.Unlock()
		}
	}
}

// ================= alert for host =================

func (a *AlertMgr) hostAlert(host string, lines []string) {
	cfg := a.cfg.Get()
	title := "宿主机资源告警"
	if host != "" {
		title += "（" + host + "）"
	}
	body := strings.Join(lines, "\n") + "\n时间：" + time.Now().Format("2006-01-02 15:04:05")
	rec := struct {
		ID       int64     `json:"id"`
		TS       time.Time `json:"ts"`
		Kind     string    `json:"kind"`
		Title    string    `json:"title"`
		Body     string    `json:"body"`
		Count    int       `json:"count"`
		Delivery string    `json:"delivery"`
	}{TS: time.Now(), Kind: "down", Title: title, Body: body, Count: 1, Delivery: "浏览器"}
	if cfg.WebhookURL != "" {
		rec.Delivery = "浏览器+Webhook"
	}
	ctx := context.Background()
	a.db.QueryRow(ctx, `INSERT INTO alerts(ts,folder_path,kind,title,body,count,delivery) VALUES($1,'宿主机','host',$2,$3,1,$4) RETURNING id`,
		rec.TS, rec.Title, rec.Body, rec.Delivery).Scan(&rec.ID)
	b, _ := json.Marshal(rec)
	a.hub.Send("alert", b)
	if cfg.WebhookURL != "" {
		go func(id int64) {
			if err := sendWebhook(cfg, cfg.TitlePrefix+" "+title, body, "down", "宿主机", 1); err != nil {
				a.db.Exec(context.Background(), `UPDATE alerts SET err=$2 WHERE id=$1`, id, err.Error())
			}
		}(rec.ID)
	}
}

// ================= HTTP handlers =================

func (a *API) hostStatus(w http.ResponseWriter, r *http.Request) {
	h := &a.e.host
	h.mu.Lock()
	cur := h.cur
	cur.DBBytes = h.dbBytes
	var ring []HostPoint
	if r.URL.Query().Get("history") == "1" {
		ring = append(ring, h.ring...)
	}
	h.mu.Unlock()
	s := a.e.Sys()
	writeJSON(w, 200, map[string]any{"host": cur, "history": ring, "monitor_enabled": s.MonitorEnabled,
		"disabled_at": s.DisabledAt, "disabled_by": s.DisabledBy,
		"thresholds": map[string]int{"cpu": s.HostCPU, "mem": s.HostMem, "disk": s.HostDisk}})
}

func (a *API) setMonitor(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if readJSON(r, &in) != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	e := a.e
	s := e.Sys()
	if s.MonitorEnabled == in.Enabled {
		writeJSON(w, 200, map[string]any{"monitor_enabled": s.MonitorEnabled})
		return
	}
	s.MonitorEnabled = in.Enabled
	if in.Enabled {
		s.DisabledAt, s.DisabledBy = nil, ""
	} else {
		now := time.Now()
		s.DisabledAt, s.DisabledBy = &now, sessOf(r).User
	}
	if err := e.saveSys(r.Context(), s); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if in.Enabled { // restart every active test right away, with a fresh failure counter
		e.mu.Lock()
		now := time.Now()
		i := 0
		for _, t := range e.tests {
			t.fails = 0
			t.next = now.Add(time.Duration(i%5000) * time.Millisecond) // spread over up to 5s
			i++
		}
		e.mu.Unlock()
	}
	b, _ := json.Marshal(map[string]any{"monitor_enabled": s.MonitorEnabled, "disabled_at": s.DisabledAt, "disabled_by": s.DisabledBy})
	a.hub.Send("monitor", b)
	log.Printf("monitor enabled=%v by %s", in.Enabled, sessOf(r).User)
	writeJSON(w, 200, map[string]any{"monitor_enabled": s.MonitorEnabled})
}

func (a *API) storage(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.e.storageInfo(r.Context()))
}

func (a *API) saveSysSettings(w http.ResponseWriter, r *http.Request) {
	var in SysSettings
	if readJSON(r, &in) != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	s := a.e.Sys()
	in.MonitorEnabled, in.DisabledAt, in.DisabledBy = s.MonitorEnabled, s.DisabledAt, s.DisabledBy
	if err := a.e.saveSys(r.Context(), in); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, a.e.Sys())
}

var cleanupMu sync.Mutex

func (a *API) cleanupNow(w http.ResponseWriter, r *http.Request) {
	if !cleanupMu.TryLock() {
		fail(w, 409, "清理正在进行，请稍候")
		return
	}
	defer cleanupMu.Unlock()
	full := r.URL.Query().Get("full") == "1"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	res, err := a.e.runCleanup(ctx, full)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("cleanup full=%v by %s: %+v", full, sessOf(r).User, res)
	writeJSON(w, 200, res)
}
