package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
)

// ---------------- ICMP: one raw socket, async batch send, unified timeout ----------------

var pingMagic = []byte("PINGMON1")

type pingReq struct {
	key      uint64
	ip       net.IP
	timeout  time.Duration
	sent     time.Time
	deadline time.Time
	cb       func(ok bool, rtt time.Duration, msg string)
}

type Pinger struct {
	conn  *net.IPConn
	id    int
	next  atomic.Uint64
	mu    sync.Mutex
	pend  map[uint64]*pingReq
	sendq chan *pingReq
	pps   int
	Sent  atomic.Uint64
	Recv  atomic.Uint64
	Lost  atomic.Uint64
}

func NewPinger(pps int) (*Pinger, error) {
	pc, err := net.ListenPacket("ip4:icmp", "0.0.0.0")
	if err != nil {
		return nil, err
	}
	conn := pc.(*net.IPConn)
	conn.SetReadBuffer(8 << 20)
	conn.SetWriteBuffer(4 << 20)
	var b [2]byte
	rand.Read(b[:])
	p := &Pinger{conn: conn, id: int(binary.BigEndian.Uint16(b[:])), pend: map[uint64]*pingReq{},
		sendq: make(chan *pingReq, 200000), pps: pps}
	go p.recvLoop()
	go p.sendLoop()
	go p.sweepLoop()
	return p, nil
}

func (p *Pinger) Ping(ip net.IP, timeout time.Duration, cb func(bool, time.Duration, string)) {
	r := &pingReq{key: p.next.Add(1), ip: ip.To4(), timeout: timeout, cb: cb}
	if r.ip == nil {
		cb(false, 0, "仅支持 IPv4")
		return
	}
	select {
	case p.sendq <- r:
	default:
		cb(false, 0, "发送队列已满")
	}
}

func (p *Pinger) sendLoop() {
	// token bucket: pps packets per second, refilled every 10ms
	perTick := p.pps / 100
	if perTick < 1 {
		perTick = 1
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	budget := perTick
	for r := range p.sendq {
		for budget <= 0 {
			<-tick.C
			budget = perTick
		}
		budget--
		data := make([]byte, 32)
		copy(data, pingMagic)
		binary.BigEndian.PutUint64(data[8:16], r.key)
		msg := icmp.Message{Type: ipv4.ICMPTypeEcho, Code: 0,
			Body: &icmp.Echo{ID: p.id, Seq: int(r.key & 0xffff), Data: data}}
		wb, _ := msg.Marshal(nil)
		now := time.Now()
		r.sent = now
		r.deadline = now.Add(r.timeout)
		p.mu.Lock()
		p.pend[r.key] = r
		p.mu.Unlock()
		if _, err := p.conn.WriteTo(wb, &net.IPAddr{IP: r.ip}); err != nil {
			p.mu.Lock()
			_, still := p.pend[r.key]
			delete(p.pend, r.key)
			p.mu.Unlock()
			if still {
				r.cb(false, 0, "发送失败: "+shortErr(err))
			}
			continue
		}
		p.Sent.Add(1)
	}
}

func (p *Pinger) recvLoop() {
	buf := make([]byte, 2048)
	for {
		n, peer, err := p.conn.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		now := time.Now()
		m, err := icmp.ParseMessage(1, buf[:n])
		if err != nil || m.Type != ipv4.ICMPTypeEchoReply {
			continue
		}
		e, ok := m.Body.(*icmp.Echo)
		if !ok || e.ID != p.id || len(e.Data) < 16 || !bytes.Equal(e.Data[:8], pingMagic) {
			continue
		}
		key := binary.BigEndian.Uint64(e.Data[8:16])
		p.mu.Lock()
		r := p.pend[key]
		if r != nil {
			if ipa, ok := peer.(*net.IPAddr); ok && !ipa.IP.Equal(r.ip) {
				r = nil
			} else {
				delete(p.pend, key)
			}
		}
		p.mu.Unlock()
		if r != nil {
			p.Recv.Add(1)
			r.cb(true, now.Sub(r.sent), "")
		}
	}
}

func (p *Pinger) sweepLoop() {
	t := time.NewTicker(50 * time.Millisecond)
	for now := range t.C {
		var exp []*pingReq
		p.mu.Lock()
		for k, r := range p.pend {
			if now.After(r.deadline) {
				exp = append(exp, r)
				delete(p.pend, k)
			}
		}
		p.mu.Unlock()
		for _, r := range exp {
			p.Lost.Add(1)
			r.cb(false, 0, "请求超时")
		}
	}
}

func (p *Pinger) Pending() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.pend) + len(p.sendq)
}

// ---------------- DNS cache ----------------

type dnsEntry struct {
	ip  net.IP
	err error
	exp time.Time
}

type Resolver struct {
	mu sync.Mutex
	m  map[string]dnsEntry
}

func (r *Resolver) Resolve(host string) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return ip, nil
	}
	r.mu.Lock()
	if e, ok := r.m[host]; ok && time.Now().Before(e.exp) {
		r.mu.Unlock()
		return e.ip, e.err
	}
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	e := dnsEntry{exp: time.Now().Add(5 * time.Minute)}
	if err != nil || len(ips) == 0 {
		e.err = fmt.Errorf("域名解析失败")
		e.exp = time.Now().Add(30 * time.Second)
	} else {
		e.ip = ips[0]
	}
	r.mu.Lock()
	r.m[host] = e
	r.mu.Unlock()
	return e.ip, e.err
}

// ---------------- TCP / HTTP ----------------

func probeTCP(target string, timeout time.Duration) (bool, time.Duration, string) {
	if _, _, err := net.SplitHostPort(target); err != nil {
		return false, 0, "目标格式应为 主机:端口"
	}
	start := time.Now()
	c, err := net.DialTimeout("tcp", target, timeout)
	if err != nil {
		return false, 0, shortErr(err)
	}
	d := time.Since(start)
	c.Close()
	return true, d, ""
}

var (
	httpStrict   = newHTTPClient(false)
	httpInsecure = newHTTPClient(true)
)

func newHTTPClient(insecure bool) *http.Client {
	tr := &http.Transport{
		Proxy:               nil,
		DisableKeepAlives:   true,
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: insecure},
		MaxIdleConnsPerHost: 0,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
	}
	return &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("重定向过多")
		}
		return nil
	}}
}

func probeHTTP(target string, opts TestOpts, timeout time.Duration) (bool, time.Duration, string) {
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		target = "http://" + target
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return false, 0, "URL 无效"
	}
	req.Header.Set("User-Agent", "PingMon/1.0")
	cl := httpStrict
	if opts.IgnoreTLS {
		cl = httpInsecure
	}
	start := time.Now()
	resp, err := cl.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, 0, "请求超时"
		}
		return false, 0, shortErr(err)
	}
	defer resp.Body.Close()
	var body []byte
	if opts.Keyword != "" {
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	} else {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	}
	d := time.Since(start)
	if !statusMatch(resp.StatusCode, opts.Expect) {
		return false, d, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	if opts.Keyword != "" && !bytes.Contains(body, []byte(opts.Keyword)) {
		return false, d, "未找到关键字"
	}
	return true, d, fmt.Sprintf("HTTP %d", resp.StatusCode)
}

func statusMatch(code int, expect string) bool {
	expect = strings.TrimSpace(expect)
	if expect == "" {
		return code >= 200 && code < 400
	}
	for _, part := range strings.Split(expect, ",") {
		part = strings.TrimSpace(part)
		if a, b, ok := strings.Cut(part, "-"); ok {
			lo, _ := strconv.Atoi(strings.TrimSpace(a))
			hi, _ := strconv.Atoi(strings.TrimSpace(b))
			if code >= lo && code <= hi {
				return true
			}
		} else if v, err := strconv.Atoi(part); err == nil && v == code {
			return true
		}
	}
	return false
}

func shortErr(err error) string {
	s := err.Error()
	switch {
	case strings.Contains(s, "connection refused"):
		return "连接被拒绝"
	case strings.Contains(s, "i/o timeout"), strings.Contains(s, "deadline exceeded"):
		return "连接超时"
	case strings.Contains(s, "no route to host"):
		return "无路由到主机"
	case strings.Contains(s, "network is unreachable"):
		return "网络不可达"
	case strings.Contains(s, "no such host"):
		return "域名解析失败"
	case strings.Contains(s, "certificate"):
		return "证书错误"
	case strings.Contains(s, "connection reset"):
		return "连接被重置"
	}
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}
