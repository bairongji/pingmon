package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ---------------- global config (kv table) ----------------

type Config struct {
	WebhookURL    string `json:"webhook_url"`
	WebhookFormat string `json:"webhook_format"` // generic | wecom | dingtalk | feishu
	// outbound proxy for the webhook only (probes never use it): "" = direct (HTTPS_PROXY env
	// still applies), else http://host:port or socks5://[user:pass@]host:port — e.g. egress-gw
	WebhookProxy string `json:"webhook_proxy"`
	AlertWindow   int    `json:"alert_window"`   // seconds to collect events before deciding merge
	MassCooldown  int    `json:"mass_cooldown"`  // seconds after a mass alert during which new downs in that folder are merged
	RatePerMin    int    `json:"rate_per_min"`   // webhook messages per minute
	TitlePrefix   string `json:"title_prefix"`
	// up to 4 IPv4 addresses the monitor should always reach (gateway, core switch, public DNS…);
	// empty = self-outage detection off
	SelfAnchors []string `json:"self_anchors"`
}

const maxAnchors = 4

func defaultConfig() Config {
	return Config{WebhookFormat: "generic", AlertWindow: 10, MassCooldown: 300, RatePerMin: 20, TitlePrefix: "[PingMon]",
		SelfAnchors: defaultAnchors()}
}

// defaultAnchors: used until the anchors are saved in the web UI. PINGMON_ANCHORS_DEFAULT overrides
// the built-in public DNS list (comma separated; set but empty = detection off by default, which is
// what an intranet without Internet access needs: public anchors would never answer there).
func defaultAnchors() []string {
	v, ok := os.LookupEnv("PINGMON_ANCHORS_DEFAULT")
	if !ok {
		return []string{"223.5.5.5", "119.29.29.29", "1.1.1.1", "8.8.8.8"}
	}
	out, err := normAnchors(strings.Split(v, ","))
	if err != nil {
		log.Printf("PINGMON_ANCHORS_DEFAULT ignored: %v", err)
		return []string{}
	}
	return out
}

// normAnchors trims, drops empty entries and duplicates, and checks every entry is an IPv4 address.
func normAnchors(in []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, x := range in {
		x = strings.TrimSpace(x)
		if x == "" || seen[x] {
			continue
		}
		ip := net.ParseIP(x)
		if ip == nil || ip.To4() == nil {
			return nil, fmt.Errorf("断网判断基准「%s」不是 IPv4 地址", x)
		}
		seen[x] = true
		out = append(out, ip.To4().String())
	}
	if len(out) > maxAnchors {
		return nil, fmt.Errorf("断网判断基准最多 %d 个", maxAnchors)
	}
	return out, nil
}

type ConfigStore struct {
	mu  sync.RWMutex
	cfg Config
	db  *pgxpool.Pool
}

func (c *ConfigStore) Load(ctx context.Context) {
	cfg := defaultConfig()
	var raw []byte
	if err := c.db.QueryRow(ctx, `SELECT v FROM kv WHERE k='config'`).Scan(&raw); err == nil {
		json.Unmarshal(raw, &cfg)
	}
	c.mu.Lock()
	c.cfg = cfg
	c.mu.Unlock()
}

func (c *ConfigStore) Get() Config {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg
}

func (c *ConfigStore) Save(ctx context.Context, cfg Config) error {
	if cfg.AlertWindow < 1 {
		cfg.AlertWindow = 1
	}
	if cfg.AlertWindow > 600 {
		cfg.AlertWindow = 600
	}
	if cfg.MassCooldown < 0 {
		cfg.MassCooldown = 0
	}
	if cfg.RatePerMin < 1 {
		cfg.RatePerMin = 1
	}
	an, err := normAnchors(cfg.SelfAnchors)
	if err != nil {
		return &inputError{err.Error()}
	}
	cfg.SelfAnchors = an
	px, err := normProxy(cfg.WebhookProxy)
	if err != nil {
		return &inputError{err.Error()}
	}
	cfg.WebhookProxy = px
	b, _ := json.Marshal(cfg)
	if _, err := c.db.Exec(ctx, `INSERT INTO kv(k,v) VALUES('config',$1) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, b); err != nil {
		return err
	}
	c.mu.Lock()
	c.cfg = cfg
	c.mu.Unlock()
	return nil
}

// inputError: a validation problem in what the user submitted (HTTP 400, not 500)
type inputError struct{ msg string }

func (e *inputError) Error() string { return e.msg }

// ---------------- alert manager: per-folder merge + rate limit ----------------

type alertGroup struct {
	folder int64
	kind   string
	first  time.Time
	items  []StatusChange
	eff    Eff
}

type AlertRecord struct {
	ID         int64     `json:"id"`
	TS         time.Time `json:"ts"`
	FolderID   int64     `json:"folder_id"`
	FolderPath string    `json:"folder_path"`
	Kind       string    `json:"kind"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	Count      int       `json:"count"`
	Delivery   string    `json:"delivery"`
	Err        string    `json:"err"`
}

type AlertMgr struct {
	db       *pgxpool.Pool
	eng      *Engine
	hub      *Hub
	cfg      *ConfigStore
	mu       sync.Mutex
	groups   map[string]*alertGroup
	cooldown map[int64]time.Time
	tokens   float64
	lastFill time.Time
	held     []string // titles suppressed by rate limit

	// self-outage detection (fields below are only touched by the Run goroutine, except recentDowns)
	recentDowns []time.Time    // down transitions in the last minute (guarded by mu)
	selfDown    bool           // the monitor host itself has lost network
	selfSince   time.Time      // when selfDown started
	selfChecked time.Time      // last anchor check
	recoveredAt time.Time      // when selfDown ended
	suppressed  map[int64]bool // tests whose down alert was held back during selfDown
	suppressedN int
}

func NewAlertMgr(db *pgxpool.Pool, eng *Engine, hub *Hub, cfg *ConfigStore) *AlertMgr {
	return &AlertMgr{db: db, eng: eng, hub: hub, cfg: cfg, groups: map[string]*alertGroup{},
		cooldown: map[int64]time.Time{}, suppressed: map[int64]bool{}, tokens: float64(cfg.Get().RatePerMin), lastFill: time.Now()}
}

// Push is called with engine lock held: must not block.
func (a *AlertMgr) Push(ch StatusChange, eff Eff) {
	kind := "up"
	if ch.New == "down" {
		kind = "down"
	}
	key := fmt.Sprintf("%d/%s", ch.FolderID, kind)
	a.mu.Lock()
	g := a.groups[key]
	if g == nil {
		g = &alertGroup{folder: ch.FolderID, kind: kind, first: time.Now(), eff: eff}
		a.groups[key] = g
	}
	g.items = append(g.items, ch)
	if kind == "down" {
		a.recentDowns = append(a.recentDowns, time.Now())
	}
	a.mu.Unlock()
}

func (a *AlertMgr) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			cfg := a.cfg.Get()
			win := time.Duration(cfg.AlertWindow) * time.Second
			var ready []*alertGroup
			a.mu.Lock()
			for k, g := range a.groups {
				if now.Sub(g.first) >= win {
					ready = append(ready, g)
					delete(a.groups, k)
				}
			}
			// refill tokens
			a.tokens += now.Sub(a.lastFill).Minutes() * float64(cfg.RatePerMin)
			if a.tokens > float64(cfg.RatePerMin) {
				a.tokens = float64(cfg.RatePerMin)
			}
			a.lastFill = now
			cut := now.Add(-time.Minute)
			i := 0
			for i < len(a.recentDowns) && a.recentDowns[i].Before(cut) {
				i++
			}
			a.recentDowns = a.recentDowns[i:]
			recent := len(a.recentDowns)
			a.mu.Unlock()
			sort.Slice(ready, func(i, j int) bool { return ready[i].first.Before(ready[j].first) })
			ready = a.selfCheck(ctx, cfg, now, ready, recent)
			for _, g := range ready {
				a.flushGroup(ctx, g, cfg, now)
			}
			a.flushHeld(ctx, cfg)
		}
	}
}

func (a *AlertMgr) flushGroup(ctx context.Context, g *alertGroup, cfg Config, now time.Time) {
	path := a.eng.folderPath(g.folder)
	if path == "" {
		path = "(已删除的文件夹)"
	}
	n := len(g.items)
	a.mu.Lock()
	cooling := a.cooldown[g.folder].After(now)
	mass := n >= g.eff.MassThreshold
	if g.kind == "down" && mass {
		a.cooldown[g.folder] = now.Add(time.Duration(cfg.MassCooldown) * time.Second)
	}
	a.mu.Unlock()

	if mass || (g.kind == "down" && cooling && n > 1) {
		var title string
		if g.kind == "down" {
			title = fmt.Sprintf("【大面积掉线】%s：%d 个目标掉线", path, n)
			if !mass {
				title = fmt.Sprintf("【持续掉线】%s：又有 %d 个目标掉线", path, n)
			}
		} else {
			title = fmt.Sprintf("【批量恢复】%s：%d 个目标恢复", path, n)
		}
		a.emit(ctx, g, cfg, path, "mass_"+g.kind, title, listItems(g.items, 30), n)
		return
	}
	for _, it := range g.items {
		var title, body string
		if g.kind == "down" {
			title = fmt.Sprintf("【掉线】%s %s", it.TestName, it.Target)
			body = fmt.Sprintf("文件夹：%s\n目标：%s (%s)\n原因：%s\n时间：%s", path, it.TestName, it.Target, it.Msg, it.TS.Format("2006-01-02 15:04:05"))
		} else {
			title = fmt.Sprintf("【恢复】%s %s", it.TestName, it.Target)
			body = fmt.Sprintf("文件夹：%s\n目标：%s (%s)\n回复：%d ms\n时间：%s", path, it.TestName, it.Target, it.Ms, it.TS.Format("2006-01-02 15:04:05"))
		}
		a.emit(ctx, &alertGroup{folder: g.folder, kind: g.kind, items: []StatusChange{it}, eff: g.eff}, cfg, path, g.kind, title, body, 1)
	}
}

// ---------------- self-outage: the monitor host itself lost network ----------------

// Anchors (Config.SelfAnchors) are addresses the monitor should always reach. If many targets go
// down at once and none of the anchors answers either, the problem is the monitor's own network:
// send one alert instead of one per folder, and hold back the per-target down/up alerts until the
// network is back.
func anchorIPs(cfg Config) []net.IP {
	var out []net.IP
	for _, x := range cfg.SelfAnchors {
		if ip := net.ParseIP(strings.TrimSpace(x)); ip != nil && ip.To4() != nil {
			out = append(out, ip)
		}
	}
	return out
}

const (
	selfTriggerReady  = 3                // down items flushing in one tick that trigger an anchor check
	selfTriggerRecent = 10               // or: down transitions in the last minute
	selfRecheck       = 10 * time.Second // anchor check interval
	selfGrace         = 3 * time.Minute  // after recovery, wait this long before reporting targets still down
)

type AnchorResult struct {
	IP  string  `json:"ip"`
	OK  bool    `json:"ok"`
	Ms  float64 `json:"ms"`
	Err string  `json:"err,omitempty"`
}

// pingAnchors pings every anchor twice (1.5s timeout each, in parallel); an anchor is OK if either
// ping answers.
func (a *AlertMgr) pingAnchors(ips []net.IP) []AnchorResult {
	out := make([]AnchorResult, len(ips))
	p := a.eng.pinger
	type rr struct {
		i   int
		ok  bool
		rtt time.Duration
		msg string
	}
	ch := make(chan rr, len(ips)*2)
	for i, ip := range ips {
		out[i].IP = ip.String()
		if p == nil {
			out[i].Err = "ICMP 不可用"
			continue
		}
		for k := 0; k < 2; k++ {
			i := i
			p.Ping(ip, 1500*time.Millisecond, func(ok bool, rtt time.Duration, msg string) { ch <- rr{i, ok, rtt, msg} })
		}
	}
	if p != nil {
		for n := 0; n < len(ips)*2; n++ {
			r := <-ch
			o := &out[r.i]
			if r.ok && (!o.OK || float64(r.rtt.Microseconds())/1000 < o.Ms) {
				o.OK, o.Ms, o.Err = true, float64(r.rtt.Microseconds())/1000, ""
			} else if !r.ok && !o.OK {
				o.Err = r.msg
			}
		}
	}
	return out
}

// anchorsOK: true if at least one anchor answers. With no anchors configured, or no ICMP, we
// cannot tell, so it returns true (detection off).
func (a *AlertMgr) anchorsOK(cfg Config) bool {
	ips := anchorIPs(cfg)
	if a.eng.pinger == nil || len(ips) == 0 {
		return true
	}
	for _, r := range a.pingAnchors(ips) {
		if r.OK {
			return true
		}
	}
	return false
}

func (a *AlertMgr) selfCheck(ctx context.Context, cfg Config, now time.Time, ready []*alertGroup, recent int) []*alertGroup {
	readyDown := 0
	for _, g := range ready {
		if g.kind == "down" {
			readyDown += len(g.items)
		}
	}
	eff := a.eng.rootEff()
	if a.selfDown {
		if now.Sub(a.selfChecked) >= selfRecheck {
			a.selfChecked = now
			if a.anchorsOK(cfg) {
				a.selfDown = false
				a.recoveredAt = now
				title := fmt.Sprintf("【监控机网络恢复】中断约 %s", fmtDur(now.Sub(a.selfSince)))
				body := fmt.Sprintf("监控机自身网络中断：%s 至 %s（断网期间的告警可能没能发出）。\n期间共压下 %d 条掉线告警；%s后仍掉线的目标会再汇总发一条。",
					a.selfSince.Format("2006-01-02 15:04:05"), now.Format("15:04:05"), a.suppressedN, fmtDur(selfGrace))
				a.emit(ctx, &alertGroup{kind: "up", eff: eff}, cfg, "监控机", "self_up", title, body, a.suppressedN)
				a.suppressedN = 0
			}
		}
	} else if len(anchorIPs(cfg)) > 0 && (readyDown >= selfTriggerReady || (readyDown > 0 && recent >= selfTriggerRecent)) && now.Sub(a.selfChecked) >= selfRecheck {
		a.selfChecked = now
		if !a.anchorsOK(cfg) {
			a.selfDown = true
			a.selfSince = now
			var anchors []string
			for _, ip := range anchorIPs(cfg) {
				anchors = append(anchors, ip.String())
			}
			title := fmt.Sprintf("【监控机网络异常】1 分钟内 %d 个目标同时掉线，基准地址全部不通", recent)
			body := fmt.Sprintf("基准地址 %s 全部 ping 不通，判断是监控机自身网络故障，不是目标故障。\n网络恢复前不再逐个发送掉线告警；恢复后发一条恢复通知，并汇总仍掉线的目标。\n时间：%s",
				strings.Join(anchors, "、"), now.Format("2006-01-02 15:04:05"))
			a.emit(ctx, &alertGroup{kind: "down", eff: eff}, cfg, "监控机", "self_down", title, body, recent)
		}
	}
	out := ready[:0]
	for _, g := range ready {
		if g.kind == "down" && a.selfDown {
			for _, it := range g.items {
				a.suppressed[it.TestID] = true
			}
			a.suppressedN += len(g.items)
			continue
		}
		if g.kind == "up" && len(a.suppressed) > 0 {
			keep := g.items[:0]
			for _, it := range g.items {
				if a.suppressed[it.TestID] {
					delete(a.suppressed, it.TestID) // its down was never sent, so don't send its recovery
					continue
				}
				keep = append(keep, it)
			}
			if len(keep) == 0 {
				continue
			}
			g.items = keep
		}
		out = append(out, g)
	}
	// some time after recovery: whatever is still down was probably really down, report it once
	if !a.selfDown && len(a.suppressed) > 0 && now.Sub(a.recoveredAt) >= selfGrace {
		ids := make([]int64, 0, len(a.suppressed))
		for id := range a.suppressed {
			ids = append(ids, id)
		}
		a.suppressed = map[int64]bool{}
		if still := a.eng.stillDown(ids); len(still) > 0 {
			title := fmt.Sprintf("【网络恢复后仍掉线】%d 个目标", len(still))
			a.emit(ctx, &alertGroup{kind: "down", items: still, eff: eff}, cfg, "监控机", "mass_down", title, listItems(still, 30), len(still))
		}
	}
	return out
}

func fmtDur(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	return fmt.Sprintf("%d 小时 %d 分钟", int(d.Hours()), int(d.Minutes())%60)
}

func listItems(items []StatusChange, max int) string {
	var sb strings.Builder
	for i, it := range items {
		if i >= max {
			fmt.Fprintf(&sb, "…… 另有 %d 个\n", len(items)-max)
			break
		}
		fmt.Fprintf(&sb, "%s (%s) %s\n", it.TestName, it.Target, it.Msg)
	}
	if len(items) > 0 {
		fmt.Fprintf(&sb, "时间：%s", items[0].TS.Format("2006-01-02 15:04:05"))
	}
	return sb.String()
}

func (a *AlertMgr) emit(ctx context.Context, g *alertGroup, cfg Config, path, kind, title, body string, count int) {
	rec := AlertRecord{TS: time.Now(), FolderID: g.folder, FolderPath: path, Kind: kind, Title: title, Body: body, Count: count}
	var deliv []string
	if g.eff.Browser {
		deliv = append(deliv, "浏览器")
	}
	sendHook := false
	if g.eff.Webhook && cfg.WebhookURL != "" {
		a.mu.Lock()
		if a.tokens >= 1 {
			a.tokens--
			sendHook = true
		} else {
			a.held = append(a.held, title)
		}
		a.mu.Unlock()
		if sendHook {
			deliv = append(deliv, "Webhook")
		} else {
			deliv = append(deliv, "Webhook限速(并入汇总)")
		}
	}
	rec.Delivery = strings.Join(deliv, "+")
	if rec.Delivery == "" {
		rec.Delivery = "仅记录"
	}
	a.db.QueryRow(ctx, `INSERT INTO alerts(ts,folder_id,folder_path,kind,title,body,count,delivery) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`,
		rec.TS, rec.FolderID, rec.FolderPath, rec.Kind, rec.Title, rec.Body, rec.Count, rec.Delivery).Scan(&rec.ID)
	if g.eff.Browser {
		b, _ := json.Marshal(rec)
		a.hub.Send("alert", b)
	}
	if sendHook {
		go func(id int64) {
			if err := sendWebhookRetry(cfg, cfg.TitlePrefix+" "+title, body, kind, path, count); err != nil {
				log.Printf("webhook: %v", err)
				a.db.Exec(context.Background(), `UPDATE alerts SET err=$2 WHERE id=$1`, id, err.Error())
			}
		}(rec.ID)
	}
}

func (a *AlertMgr) flushHeld(ctx context.Context, cfg Config) {
	a.mu.Lock()
	if len(a.held) == 0 || a.tokens < 1 || cfg.WebhookURL == "" {
		a.mu.Unlock()
		return
	}
	held := a.held
	a.held = nil
	a.tokens--
	a.mu.Unlock()
	title := fmt.Sprintf("【告警汇总】限速期间另有 %d 条告警", len(held))
	var sb strings.Builder
	for i, h := range held {
		if i >= 40 {
			fmt.Fprintf(&sb, "…… 另有 %d 条\n", len(held)-40)
			break
		}
		sb.WriteString(h + "\n")
	}
	body := sb.String()
	var id int64
	a.db.QueryRow(ctx, `INSERT INTO alerts(kind,title,body,count,delivery) VALUES('summary',$1,$2,$3,'Webhook') RETURNING id`, title, body, len(held)).Scan(&id)
	go func() {
		if err := sendWebhookRetry(cfg, cfg.TitlePrefix+" "+title, body, "summary", "", len(held)); err != nil {
			a.db.Exec(context.Background(), `UPDATE alerts SET err=$2 WHERE id=$1`, id, err.Error())
		}
	}()
}

// sendWebhookRetry: up to 3 attempts (now, +5s, +15s). Not used for the "test webhook" button.
func sendWebhookRetry(cfg Config, title, body, kind, path string, count int) error {
	var err error
	for i, wait := range []time.Duration{0, 5 * time.Second, 15 * time.Second} {
		time.Sleep(wait)
		if err = sendWebhook(cfg, title, body, kind, path, count); err == nil {
			if i > 0 {
				log.Printf("webhook: ok on retry %d", i)
			}
			return nil
		}
	}
	return fmt.Errorf("重试 3 次仍失败：%w", err)
}

func sendWebhook(cfg Config, title, body, kind, path string, count int) error {
	if cfg.WebhookURL == "" {
		return fmt.Errorf("未设置 Webhook 地址")
	}
	text := title + "\n" + body
	var payload any
	switch cfg.WebhookFormat {
	case "wecom", "dingtalk":
		payload = map[string]any{"msgtype": "text", "text": map[string]string{"content": text}}
	case "feishu":
		payload = map[string]any{"msg_type": "text", "content": map[string]string{"text": text}}
	default:
		payload = map[string]any{"title": title, "text": body, "kind": kind, "folder": path, "count": count,
			"time": time.Now().Format(time.RFC3339)}
	}
	b, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", cfg.WebhookURL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client, err := webhookClient(cfg.WebhookProxy)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return explainProxyErr(cfg.WebhookProxy, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// normProxy checks the webhook proxy setting. A bare "host:port" means an HTTP proxy.
func normProxy(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	bad := fmt.Errorf("外联代理「%s」格式不对，应为 http://IP:端口 或 socks5://IP:端口", s)
	if err != nil {
		return "", bad
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return "", bad
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil || host == "" || port == "" || (u.Path != "" && u.Path != "/") {
		return "", bad
	}
	u.Path = ""
	return u.String(), nil
}

// webhookClient: the default client (honours HTTPS_PROXY) when no proxy is set, else one
// that sends through it. Built per message: alerts are rare and settings may change.
func webhookClient(proxy string) (*http.Client, error) {
	if proxy == "" {
		return http.DefaultClient, nil
	}
	p, err := normProxy(proxy)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(p)
	return &http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyURL(u),
		TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives:   true,
	}}, nil
}

func explainProxyErr(proxy string, err error) error {
	if proxy == "" {
		return err
	}
	u, _ := url.Parse(proxy)
	host := proxy
	if u != nil {
		host = u.Host
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "proxyconnect") || strings.Contains(s, "socks connect"):
		return fmt.Errorf("连不上外联代理 %s（%v）", host, err)
	case strings.Contains(s, "Forbidden"):
		return fmt.Errorf("外联代理 %s 拒绝了请求：本机不在它允许的来源里，或 Webhook 域名不在它的白名单里", host)
	case strings.Contains(s, "Service Unavailable") || strings.Contains(s, "Bad Gateway"):
		return fmt.Errorf("外联代理 %s 连不上公网（它的上游不通）", host)
	}
	return fmt.Errorf("经外联代理 %s 发送失败：%v", host, err)
}

// ---------------- SSE hub ----------------

type Hub struct {
	mu      sync.Mutex
	clients map[chan []byte]bool
}

func NewHub() *Hub { return &Hub{clients: map[chan []byte]bool{}} }

func (h *Hub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func (h *Hub) Add() chan []byte {
	c := make(chan []byte, 256)
	h.mu.Lock()
	h.clients[c] = true
	h.mu.Unlock()
	return c
}

func (h *Hub) Remove(c chan []byte) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
}

func (h *Hub) Send(event string, data []byte) {
	msg := []byte("event: " + event + "\ndata: ")
	msg = append(msg, data...)
	msg = append(msg, '\n', '\n')
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c <- msg:
		default: // slow client: disconnect it; the browser reconnects and reloads everything
			delete(h.clients, c)
			close(c)
		}
	}
}
