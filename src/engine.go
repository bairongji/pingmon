package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"math/rand"
	"net"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	bucketSec = 300
	histLen   = 288 // 24h of 5-min buckets
	ringLen   = 240
)

type result struct {
	id  int64
	ok  bool
	rtt time.Duration
	msg string
	at  time.Time
}

type Engine struct {
	db       *pgxpool.Pool
	mu       sync.Mutex
	folders  map[int64]*Folder
	rootID   int64
	tests    map[int64]*Test
	pinger   *Pinger
	resolver *Resolver
	results  chan result
	tcpSem   chan struct{}
	httpSem  chan struct{}

	pendingLog   []StatusChange
	pendingSt    map[int64]StatusChange // latest status change per test, to persist into tests table
	pendingStats map[[2]int64]bucket    // (test, bucketT) => finished bucket
	dirty        map[int64]bool
	frozen       atomic.Bool // set during config restore: stop probing and persisting before exit

	hub    *Hub
	alerts *AlertMgr

	// stats
	checks    atomic.Uint64
	startedAt time.Time
	lastRates struct {
		sync.Mutex
		checksPerSec float64
	}

	sys  SysStore
	host HostMon
}

func NewEngine(db *pgxpool.Pool, hub *Hub, pps, tcpConc, httpConc int) *Engine {
	e := &Engine{db: db, folders: map[int64]*Folder{}, tests: map[int64]*Test{},
		resolver: &Resolver{m: map[string]dnsEntry{}}, results: make(chan result, 100000),
		tcpSem: make(chan struct{}, tcpConc), httpSem: make(chan struct{}, httpConc),
		pendingStats: map[[2]int64]bucket{}, pendingSt: map[int64]StatusChange{}, dirty: map[int64]bool{}, hub: hub, startedAt: time.Now()}
	p, err := NewPinger(pps)
	if err != nil {
		log.Printf("WARNING: ICMP raw socket unavailable (%v) — ICMP tests will fail. Need root/CAP_NET_RAW.", err)
	}
	e.pinger = p
	return e
}

// ---------------- load ----------------

func (e *Engine) Load(ctx context.Context) error {
	e.loadSys(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	rows, err := e.db.Query(ctx, `SELECT id,parent_id,name,sort,paused,maint_until,settings FROM folders`)
	if err != nil {
		return err
	}
	for rows.Next() {
		f := &Folder{}
		if err := rows.Scan(&f.ID, &f.ParentID, &f.Name, &f.Sort, &f.Paused, &f.MaintUntil, &f.Settings); err != nil {
			return err
		}
		e.folders[f.ID] = f
		if f.ParentID == nil {
			e.rootID = f.ID
		}
	}
	rows.Close()
	rows, err = e.db.Query(ctx, `SELECT id,folder_id,name,type,target,opts,settings,paused,maint_until,status,status_since,last_msg,asset_tag,project,brand FROM tests`)
	if err != nil {
		return err
	}
	now := time.Now()
	for rows.Next() {
		t := &Test{ReplyMs: -1}
		if err := rows.Scan(&t.ID, &t.FolderID, &t.Name, &t.Type, &t.Target, &t.Opts, &t.Settings, &t.Paused, &t.MaintUntil, &t.Status, &t.Since, &t.Msg, &t.AssetTag, &t.Project, &t.Brand); err != nil {
			return err
		}
		e.initRuntime(t, now)
		e.tests[t.ID] = t
	}
	rows.Close()
	// last 24h buckets
	rows, err = e.db.Query(ctx, `SELECT test_id, extract(epoch from bucket)::bigint, ok, total, sum_ms, max_ms FROM stats_5m WHERE bucket > now() - interval '24 hours' ORDER BY bucket`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var b bucket
		if err := rows.Scan(&id, &b.T, &b.Ok, &b.Total, &b.Sum, &b.Max); err != nil {
			return err
		}
		if t := e.tests[id]; t != nil {
			e.pushBucket(t, b)
		}
	}
	rows.Close()
	e.recalcLocked()
	log.Printf("loaded %d folders, %d tests", len(e.folders), len(e.tests))
	return nil
}

func (e *Engine) initRuntime(t *Test, now time.Time) {
	t.ReplyMs = -1
	t.ring = make([]sample, 0, ringLen)
	t.cur = bucket{T: now.Unix() / bucketSec * bucketSec}
	// spread first checks to avoid a burst at startup
	t.next = now.Add(time.Duration(rand.Int63n(int64(5 * time.Second))))
}

// recalcLocked: compute effective settings/paths/pause states and apply pause/maint transitions.
func (e *Engine) recalcLocked() {
	now := time.Now()
	var walk func(f *Folder, parent *Folder)
	children := map[int64][]*Folder{}
	for _, f := range e.folders {
		if f.ParentID != nil {
			children[*f.ParentID] = append(children[*f.ParentID], f)
		}
	}
	walk = func(f *Folder, parent *Folder) {
		if parent == nil {
			f.Eff = defaultEff().merge(f.Settings)
			f.Path = f.Name
			f.pausedEff = f.Paused
			f.maintEff = f.MaintUntil != nil && f.MaintUntil.After(now)
		} else {
			f.Eff = parent.Eff.merge(f.Settings)
			if parent.ParentID == nil {
				f.Path = f.Name
			} else {
				f.Path = parent.Path + " / " + f.Name
			}
			f.pausedEff = parent.pausedEff || f.Paused
			f.maintEff = parent.maintEff || (f.MaintUntil != nil && f.MaintUntil.After(now))
		}
		for _, c := range children[f.ID] {
			walk(c, f)
		}
	}
	if root := e.folders[e.rootID]; root != nil {
		walk(root, nil)
	}
	for _, t := range e.tests {
		f := e.folders[t.FolderID]
		if f == nil {
			continue
		}
		t.eff = f.Eff.merge(t.Settings)
		paused := f.pausedEff || t.Paused
		maint := f.maintEff || (t.MaintUntil != nil && t.MaintUntil.After(now))
		switch {
		case paused && (t.Status != "paused" || t.Msg == "维护中"):
			e.setStatusLocked(t, "paused", -1, "已暂停", now)
		case !paused && maint && (t.Status != "paused" || t.Msg != "维护中"):
			e.setStatusLocked(t, "paused", -1, "维护中", now)
		case !paused && !maint && t.Status == "paused":
			e.setStatusLocked(t, "up", -1, "已恢复监控", now)
			t.fails = 0
			t.next = now
		}
	}
}

func (e *Engine) setStatusLocked(t *Test, st string, ms int, msg string, now time.Time) {
	old := t.Status
	t.Status = st
	t.Since = now
	t.Msg = msg
	ch := StatusChange{TS: now, TestID: t.ID, TestName: t.Name, Target: t.Target, FolderID: t.FolderID, Old: old, New: st, Ms: ms, Msg: msg}
	e.pendingLog = append(e.pendingLog, ch)
	e.pendingSt[t.ID] = ch
	e.dirty[t.ID] = true
	if e.alerts == nil {
		return
	}
	if st == "down" && old != "down" && t.eff.AlertDown {
		e.alerts.Push(ch, t.eff)
	} else if old == "down" && st == "up" && t.eff.AlertUp {
		e.alerts.Push(ch, t.eff)
	}
}

// ---------------- run loops ----------------

func (e *Engine) Run(ctx context.Context) {
	go e.processResults(ctx)
	go e.flushLoop(ctx)
	go e.broadcastLoop(ctx)
	go e.maintLoop(ctx)
	go e.cleanupLoop(ctx)
	go e.hostLoop(ctx)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			e.schedule(now)
		}
	}
}

type job struct {
	id      int64
	typ     string
	target  string
	opts    TestOpts
	timeout time.Duration
}

func (e *Engine) schedule(now time.Time) {
	if !e.monitorOn() || e.frozen.Load() {
		return
	}
	var jobs []job
	e.mu.Lock()
	for _, t := range e.tests {
		if t.running || now.Before(t.next) || t.Status == "paused" || t.Status == "maint" {
			continue
		}
		t.running = true
		jobs = append(jobs, job{t.ID, t.Type, t.Target, t.Opts, time.Duration(t.eff.Timeout) * time.Millisecond})
	}
	e.mu.Unlock()
	for _, j := range jobs {
		e.dispatch(j)
	}
}

func (e *Engine) dispatch(j job) {
	report := func(ok bool, rtt time.Duration, msg string) {
		e.results <- result{id: j.id, ok: ok, rtt: rtt, msg: msg, at: time.Now()}
	}
	switch j.typ {
	case "icmp":
		if e.pinger == nil {
			report(false, 0, "ICMP 不可用(无原始套接字权限)")
			return
		}
		if ip := net.ParseIP(j.target); ip != nil {
			e.pinger.Ping(ip, j.timeout, report)
			return
		}
		go func() {
			ip, err := e.resolver.Resolve(j.target)
			if err != nil {
				report(false, 0, err.Error())
				return
			}
			e.pinger.Ping(ip, j.timeout, report)
		}()
	case "tcp":
		go func() {
			e.tcpSem <- struct{}{}
			defer func() { <-e.tcpSem }()
			report(probeTCP(j.target, j.timeout))
		}()
	case "http":
		go func() {
			e.httpSem <- struct{}{}
			defer func() { <-e.httpSem }()
			report(probeHTTP(j.target, j.opts, j.timeout))
		}()
	default:
		report(false, 0, "未知类型")
	}
}

func (e *Engine) processResults(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-e.results:
			e.mu.Lock()
			e.applyResultLocked(r)
			// drain what is already queued under the same lock
			for n := 0; n < 2000; n++ {
				select {
				case r2 := <-e.results:
					e.applyResultLocked(r2)
					continue
				default:
				}
				break
			}
			e.mu.Unlock()
		}
	}
}

func (e *Engine) applyResultLocked(r result) {
	e.checks.Add(1)
	t := e.tests[r.id]
	if t == nil {
		return
	}
	t.running = false
	if t.Status == "paused" || t.Status == "maint" {
		return
	}
	now := r.at
	t.LastCheck = now
	ms := -1
	if r.ok {
		ms = int(r.rtt / time.Millisecond)
	}
	t.ReplyMs = ms
	e.recordSample(t, now, ms)
	e.dirty[t.ID] = true
	if r.ok {
		t.fails = 0
		st := "up"
		if t.Status != st {
			e.setStatusLocked(t, st, ms, r.msg, now)
		} else {
			t.Msg = r.msg
		}
		t.next = now.Add(time.Duration(t.eff.Interval) * time.Second)
		return
	}
	t.fails++
	if t.fails >= t.eff.FailCount {
		if t.Status != "down" {
			e.setStatusLocked(t, "down", -1, r.msg, now)
		} else {
			t.Msg = r.msg
		}
		t.next = now.Add(time.Duration(t.eff.Interval) * time.Second)
	} else {
		// not yet down: quick retry
		t.Msg = r.msg + " (失败 " + itoa(t.fails) + "/" + itoa(t.eff.FailCount) + ")"
		t.next = now.Add(time.Duration(t.eff.Retry) * time.Second)
	}
}

func (e *Engine) recordSample(t *Test, now time.Time, ms int) {
	s := sample{T: now.UnixMilli(), Ms: int32(ms)}
	if len(t.ring) < ringLen {
		t.ring = append(t.ring, s)
	} else {
		t.ring[t.ringPos] = s
		t.ringPos = (t.ringPos + 1) % ringLen
	}
	bt := now.Unix() / bucketSec * bucketSec
	if bt != t.cur.T {
		if t.cur.Total > 0 {
			e.pushBucket(t, t.cur)
			e.pendingStats[[2]int64{t.ID, t.cur.T}] = t.cur
		}
		t.cur = bucket{T: bt}
	}
	t.cur.Total++
	if ms >= 0 {
		t.cur.Ok++
		t.cur.Sum += int64(ms)
		if int32(ms) > t.cur.Max {
			t.cur.Max = int32(ms)
		}
	}
}

func (e *Engine) pushBucket(t *Test, b bucket) {
	t.hist = append(t.hist, b)
	t.ok24 += int64(b.Ok)
	t.tot24 += int64(b.Total)
	cut := time.Now().Unix() - 86400
	for len(t.hist) > 0 && (len(t.hist) > histLen || t.hist[0].T < cut) {
		t.ok24 -= int64(t.hist[0].Ok)
		t.tot24 -= int64(t.hist[0].Total)
		t.hist = t.hist[1:]
	}
}

func (t *Test) uptime() float64 {
	tot := t.tot24 + int64(t.cur.Total)
	if tot == 0 {
		return -1
	}
	return float64(t.ok24+int64(t.cur.Ok)) * 100 / float64(tot)
}

func (t *Test) view() TestView {
	v := TestView{ID: t.ID, FolderID: t.FolderID, Name: t.Name, Type: t.Type, Target: t.Target, AssetTag: t.AssetTag, Project: t.Project, Brand: t.Brand, Opts: t.Opts,
		Settings: t.Settings, Paused: t.Paused, MaintUntil: t.MaintUntil, Status: t.Status, Since: t.Since.Truncate(time.Second),
		Msg: t.Msg, Ms: t.ReplyMs, Uptime: math.Round(t.uptime()*100) / 100, Fails: t.fails}
	if !t.LastCheck.IsZero() {
		lc := t.LastCheck.Truncate(time.Second)
		v.LastCheck = &lc
	}
	return v
}

// ---------------- persistence ----------------

func (e *Engine) flushLoop(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	n := 0
	for {
		select {
		case <-ctx.Done():
			e.stashCurrentBuckets()
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			e.flush(fctx, true)
			cancel()
			return
		case <-t.C:
			n++
			e.flush(ctx, n%30 == 0)
		}
	}
}

// stashCurrentBuckets moves every test's in-progress 5-minute bucket into pendingStats so it is
// written on shutdown (after restart the same bucket continues and ON CONFLICT adds the two parts).
func (e *Engine) stashCurrentBuckets() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range e.tests {
		if t.cur.Total > 0 {
			addBucket(e.pendingStats, [2]int64{t.ID, t.cur.T}, t.cur)
			t.cur = bucket{T: t.cur.T}
		}
	}
}

func addBucket(m map[[2]int64]bucket, k [2]int64, b bucket) {
	if o, ok := m[k]; ok {
		o.Ok += b.Ok
		o.Total += b.Total
		o.Sum += b.Sum
		if b.Max > o.Max {
			o.Max = b.Max
		}
		b = o
	}
	m[k] = b
}

// cap for data kept in memory while the database is unreachable
const maxPendingLog = 200000

// flushErr logs write failures at most every 30s (first one immediately) and notes the recovery.
var flushErrState struct {
	sync.Mutex
	failing bool
	last    time.Time
	n       int
}

func flushErr(what string, err error) {
	f := &flushErrState
	f.Lock()
	defer f.Unlock()
	f.n++
	if !f.failing || time.Since(f.last) >= 30*time.Second {
		log.Printf("flush %s failed (kept in memory, retrying; %d failures so far): %v", what, f.n, err)
		f.last = time.Now()
	}
	f.failing = true
}

func flushOK() {
	f := &flushErrState
	f.Lock()
	defer f.Unlock()
	if f.failing {
		log.Printf("flush: database writable again, buffered data written (%d failed attempts)", f.n)
		f.failing, f.n = false, 0
	}
}

// flush writes pending status changes and finished buckets. Anything that fails to write is put
// back and retried on the next flush instead of being dropped.
func (e *Engine) flush(ctx context.Context, withStats bool) {
	if e.frozen.Load() {
		return
	}
	failed, wrote := false, false // only a write that actually succeeded proves the database is back
	defer func() {
		if wrote && !failed {
			flushOK()
		}
	}()
	e.mu.Lock()
	logs := e.pendingLog
	e.pendingLog = nil
	sts := e.pendingSt
	if len(sts) > 0 {
		e.pendingSt = map[int64]StatusChange{}
	}
	var stats map[[2]int64]bucket
	if withStats && len(e.pendingStats) > 0 {
		stats = e.pendingStats
		e.pendingStats = map[[2]int64]bucket{}
	}
	e.mu.Unlock()
	if len(logs) > 0 {
		rows := make([][]any, 0, len(logs))
		for _, c := range logs {
			rows = append(rows, []any{c.TS, c.TestID, c.TestName, c.Target, c.FolderID, c.Old, c.New, c.Ms, c.Msg})
		}
		if _, err := e.db.CopyFrom(ctx, pgx.Identifier{"status_log"},
			[]string{"ts", "test_id", "test_name", "target", "folder_id", "old_status", "new_status", "reply_ms", "msg"},
			pgx.CopyFromRows(rows)); err != nil {
			failed = true
			flushErr(fmt.Sprintf("status_log (%d rows)", len(logs)), err)
			e.mu.Lock()
			e.pendingLog = append(logs, e.pendingLog...)
			if n := len(e.pendingLog) - maxPendingLog; n > 0 {
				log.Printf("flush status_log: database unreachable too long, dropping %d oldest rows", n)
				e.pendingLog = e.pendingLog[n:]
			}
			e.mu.Unlock()
		} else {
			wrote = true
		}
	}
	if len(sts) > 0 {
		ids := make([]int64, 0, len(sts))
		st := make([]string, 0, len(sts))
		ts := make([]time.Time, 0, len(sts))
		msgs := make([]string, 0, len(sts))
		for id, c := range sts {
			ids = append(ids, id)
			st = append(st, c.New)
			ts = append(ts, c.TS)
			msgs = append(msgs, c.Msg)
		}
		if _, err := e.db.Exec(ctx, `UPDATE tests t SET status=u.s, status_since=u.ts, last_msg=u.m
			FROM unnest($1::bigint[], $2::text[], $3::timestamptz[], $4::text[]) AS u(id,s,ts,m) WHERE t.id=u.id`,
			ids, st, ts, msgs); err != nil {
			failed = true
			flushErr("tests", err)
			e.mu.Lock()
			for id, c := range sts {
				if _, newer := e.pendingSt[id]; !newer {
					e.pendingSt[id] = c
				}
			}
			e.mu.Unlock()
		} else {
			wrote = true
		}
	}
	if len(stats) > 0 {
		var ids []int64
		var bts []time.Time
		var oks, tots, maxs []int32
		var sums []int64
		for k, b := range stats {
			ids = append(ids, k[0])
			bts = append(bts, time.Unix(b.T, 0))
			oks = append(oks, b.Ok)
			tots = append(tots, b.Total)
			sums = append(sums, b.Sum)
			maxs = append(maxs, b.Max)
		}
		if _, err := e.db.Exec(ctx, `INSERT INTO stats_5m(test_id,bucket,ok,total,sum_ms,max_ms)
			SELECT * FROM unnest($1::bigint[], $2::timestamptz[], $3::int[], $4::int[], $5::bigint[], $6::int[])
			ON CONFLICT (test_id,bucket) DO UPDATE SET ok=stats_5m.ok+excluded.ok, total=stats_5m.total+excluded.total,
			sum_ms=stats_5m.sum_ms+excluded.sum_ms, max_ms=GREATEST(stats_5m.max_ms, excluded.max_ms)`,
			ids, bts, oks, tots, sums, maxs); err != nil {
			failed = true
			flushErr(fmt.Sprintf("stats (%d buckets)", len(stats)), err)
			e.mu.Lock()
			for k, b := range stats {
				addBucket(e.pendingStats, k, b)
			}
			e.mu.Unlock()
		} else {
			wrote = true
		}
	}
}

// Freeze stops probing and discards unsaved runtime data. Used right before the process exits
// after a config restore, so stale state of the old configuration is not written over the new one.
func (e *Engine) Freeze() {
	e.frozen.Store(true)
	e.mu.Lock()
	e.pendingLog = nil
	e.pendingSt = map[int64]StatusChange{}
	e.pendingStats = map[[2]int64]bucket{}
	e.mu.Unlock()
}

func (e *Engine) broadcastLoop(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	var hist [30]uint64
	hi := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c := e.checks.Load()
			old := hist[hi%30]
			hist[hi%30] = c
			hi++
			win := hi
			if win > 30 {
				win = 30
			}
			e.lastRates.Lock()
			e.lastRates.checksPerSec = float64(c-old) / float64(win)
			e.lastRates.Unlock()
			if e.hub.Count() == 0 {
				e.mu.Lock()
				e.dirty = map[int64]bool{}
				e.mu.Unlock()
				continue
			}
			e.mu.Lock()
			if len(e.dirty) == 0 {
				e.mu.Unlock()
				continue
			}
			views := make([]TestView, 0, len(e.dirty))
			for id := range e.dirty {
				if t := e.tests[id]; t != nil {
					views = append(views, t.view())
				}
			}
			e.dirty = map[int64]bool{}
			e.mu.Unlock()
			b, _ := json.Marshal(views)
			e.hub.Send("tests", b)
		}
	}
}

// maintenance windows that start/expire
func (e *Engine) maintLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.mu.Lock()
			e.recalcLocked()
			e.mu.Unlock()
		}
	}
}

func (e *Engine) cleanupLoop(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if cleanupMu.TryLock() {
				if r, err := e.runCleanup(ctx, false); err != nil {
					log.Printf("auto cleanup: %v", err)
				} else if r.RolledUp+r.DelLog+r.DelHourly+r.DelAlerts+r.DelOrphans > 0 {
					log.Printf("auto cleanup: %+v", r)
				}
				cleanupMu.Unlock()
			}
		}
	}
}

// ---------------- helpers for API ----------------

func (e *Engine) folderList() []Folder {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Folder, 0, len(e.folders))
	for _, f := range e.folders {
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Sort != out[j].Sort {
			return out[i].Sort < out[j].Sort
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (e *Engine) testViews() []TestView {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]TestView, 0, len(e.tests))
	for _, t := range e.tests {
		out = append(out, t.view())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// descendants (including self)
func (e *Engine) subtreeLocked(id int64) map[int64]bool {
	set := map[int64]bool{id: true}
	changed := true
	for changed {
		changed = false
		for _, f := range e.folders {
			if f.ParentID != nil && set[*f.ParentID] && !set[f.ID] {
				set[f.ID] = true
				changed = true
			}
		}
	}
	return set
}

func (e *Engine) folderPath(id int64) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if f := e.folders[id]; f != nil {
		return f.Path
	}
	return ""
}

func itoa(i int) string { return strconv.Itoa(i) }

// rootEff: effective settings of the root folder (used for alerts that belong to no folder).
func (e *Engine) rootEff() Eff {
	e.mu.Lock()
	defer e.mu.Unlock()
	if f := e.folders[e.rootID]; f != nil {
		return f.Eff
	}
	return defaultEff()
}

// stillDown returns a status record for each of ids that is currently down.
func (e *Engine) stillDown(ids []int64) []StatusChange {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []StatusChange
	for _, id := range ids {
		if t := e.tests[id]; t != nil && t.Status == "down" {
			out = append(out, StatusChange{TS: t.Since, TestID: t.ID, TestName: t.Name, Target: t.Target, FolderID: t.FolderID, Old: "up", New: "down", Ms: -1, Msg: t.Msg})
		}
	}
	return out
}
