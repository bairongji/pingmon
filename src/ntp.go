package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ================= NTP: check server clock against NTP servers, optionally write host timesyncd config =================

const hostNTPDir = "/hostntp" // bind-mounted from host /etc/systemd/timesyncd.conf.d

type NTPSettings struct {
	Servers []string `json:"servers"`
	Apply   bool     `json:"apply_host"` // write host timesyncd drop-in
}

type NTPResult struct {
	Server   string    `json:"server"`
	OK       bool      `json:"ok"`
	OffsetMs float64   `json:"offset_ms"` // NTP time - local time
	RttMs    float64   `json:"rtt_ms"`
	Err      string    `json:"err,omitempty"`
	At       time.Time `json:"at"`
}

type NTPMgr struct {
	mu      sync.Mutex
	set     NTPSettings
	results []NTPResult
	lastAt  time.Time
	applied string
}

var defaultNTP = NTPSettings{Servers: []string{"ntp.aliyun.com", "ntp.tencent.com", "cn.pool.ntp.org"}, Apply: false}

func sntpQuery(server string, timeout time.Duration) (offset, rtt time.Duration, err error) {
	if !strings.Contains(server, ":") {
		server += ":123"
	}
	c, err := net.DialTimeout("udp", server, timeout)
	if err != nil {
		return 0, 0, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(timeout))
	req := make([]byte, 48)
	req[0] = 0x23 // LI=0 VN=4 Mode=3
	t1 := time.Now()
	if _, err = c.Write(req); err != nil {
		return 0, 0, err
	}
	resp := make([]byte, 48)
	n, err := c.Read(resp)
	t4 := time.Now()
	if err != nil {
		return 0, 0, err
	}
	if n < 48 || resp[0]&0x07 != 4 {
		return 0, 0, errors.New("无效的 NTP 回复")
	}
	if resp[1] == 0 {
		return 0, 0, errors.New("服务器拒绝（KoD）")
	}
	ts := func(b []byte) time.Time {
		sec := binary.BigEndian.Uint32(b[0:4])
		frac := binary.BigEndian.Uint32(b[4:8])
		ns := (int64(frac) * 1e9) >> 32
		return time.Unix(int64(sec)-2208988800, ns)
	}
	t2, t3 := ts(resp[32:40]), ts(resp[40:48])
	offset = (t2.Sub(t1) + t3.Sub(t4)) / 2
	rtt = t4.Sub(t1) - t3.Sub(t2)
	return offset, rtt, nil
}

func (a *API) ntpLoad(ctx context.Context) {
	m := a.ntp
	var raw []byte
	s := defaultNTP
	if err := a.db.QueryRow(ctx, `SELECT v FROM kv WHERE k='ntp'`).Scan(&raw); err == nil {
		var x NTPSettings
		if json.Unmarshal(raw, &x) == nil && len(x.Servers) > 0 {
			s = x
		}
	}
	m.mu.Lock()
	m.set = s
	m.mu.Unlock()
}

func (a *API) ntpCheck() {
	m := a.ntp
	m.mu.Lock()
	servers := append([]string(nil), m.set.Servers...)
	m.mu.Unlock()
	out := make([]NTPResult, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func(i int, s string) {
			defer wg.Done()
			r := NTPResult{Server: s, At: time.Now()}
			off, rtt, err := sntpQuery(s, 3*time.Second)
			if err != nil {
				time.Sleep(500 * time.Millisecond)
				off, rtt, err = sntpQuery(s, 3*time.Second)
			}
			if err != nil {
				r.Err = err.Error()
				switch {
				case strings.Contains(r.Err, "lookup ") || strings.Contains(r.Err, "no such host"):
					r.Err = "域名解析失败（这台机器解析不了这个域名，内网请改填内网 NTP 服务器的 IP）"
				case strings.Contains(r.Err, "network is unreachable"):
					r.Err = "网络不通（这台机器连不到这个服务器）"
				case strings.Contains(r.Err, "timeout"):
					r.Err = "超时（UDP 123 不通？）"
				}
			} else {
				r.OK, r.OffsetMs, r.RttMs = true, float64(off.Microseconds())/1000, float64(rtt.Microseconds())/1000
			}
			out[i] = r
		}(i, s)
	}
	wg.Wait()
	m.mu.Lock()
	m.results, m.lastAt = out, time.Now()
	m.mu.Unlock()
}

func (a *API) ntpLoop(ctx context.Context) {
	a.ntpLoad(ctx)
	msg := a.ntpApplyHost()
	a.ntp.mu.Lock()
	a.ntp.applied = msg
	a.ntp.mu.Unlock()
	a.ntpCheck()
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.ntpCheck()
		}
	}
}

// writes /hostntp/pingmon.conf; a host systemd path unit restarts systemd-timesyncd when it changes
func (a *API) ntpApplyHost() string {
	m := a.ntp
	m.mu.Lock()
	s := m.set
	m.mu.Unlock()
	if st, err := os.Stat(hostNTPDir); err != nil || !st.IsDir() {
		return "未挂载宿主机目录，只做检测"
	}
	f := filepath.Join(hostNTPDir, "pingmon.conf")
	if !s.Apply {
		os.Remove(f)
		return "宿主机使用系统自带 NTP 设置"
	}
	body := "# 由 PingMon 网页「系统 > 时间同步」生成，请勿手改\n[Time]\nNTP=" + strings.Join(s.Servers, " ") + "\n"
	if old, _ := os.ReadFile(f); string(old) == body {
		return "已应用到宿主机"
	}
	if err := os.WriteFile(f, []byte(body), 0644); err != nil {
		return "写入宿主机配置失败：" + err.Error()
	}
	return "已应用到宿主机（timesyncd 重启中）"
}

func (a *API) ntpStatus(w http.ResponseWriter, r *http.Request) {
	m := a.ntp
	m.mu.Lock()
	out := map[string]any{"settings": m.set, "results": m.results, "last_check": m.lastAt}
	m.mu.Unlock()
	_, err := os.Stat(hostNTPDir)
	out["host_mounted"] = err == nil
	m.mu.Lock()
	out["applied"] = m.applied
	m.mu.Unlock()
	out["now"] = time.Now().UnixMilli()
	writeJSON(w, 200, out)
}

func (a *API) ntpSave(w http.ResponseWriter, r *http.Request) {
	var in NTPSettings
	if readJSON(r, &in) != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	var sv []string
	seen := map[string]bool{}
	for _, s := range in.Servers {
		for _, x := range strings.FieldsFunc(s, func(c rune) bool { return c == ',' || c == ' ' || c == '\n' || c == '，' }) {
			x = strings.TrimSpace(x)
			if x != "" && !seen[x] && len(x) < 200 {
				seen[x] = true
				sv = append(sv, x)
			}
		}
	}
	if len(sv) == 0 {
		fail(w, 400, "至少填一个 NTP 服务器")
		return
	}
	if len(sv) > 8 {
		sv = sv[:8]
	}
	in.Servers = sv
	b, _ := json.Marshal(in)
	if _, err := a.db.Exec(r.Context(), `INSERT INTO kv(k,v) VALUES('ntp',$1) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, b); err != nil {
		fail(w, 500, err.Error())
		return
	}
	a.ntp.mu.Lock()
	a.ntp.set = in
	a.ntp.mu.Unlock()
	msg := a.ntpApplyHost()
	a.ntpCheck()
	a.ntp.mu.Lock()
	a.ntp.applied = msg
	a.ntp.mu.Unlock()
	a.ntpStatus(w, r)
}

func (a *API) ntpCheckNow(w http.ResponseWriter, r *http.Request) {
	a.ntpCheck()
	a.ntpStatus(w, r)
}
