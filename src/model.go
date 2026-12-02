package main

import "time"

// Settings: folder / test level settings. nil = inherit from parent.
type Settings struct {
	Interval      *int  `json:"interval,omitempty"`       // seconds between checks
	Retry         *int  `json:"retry,omitempty"`          // seconds between retries while failing
	FailCount     *int  `json:"fail_count,omitempty"`     // consecutive failures => down
	Timeout       *int  `json:"timeout,omitempty"`        // ms
	SlowMs        *int  `json:"slow_ms,omitempty"`        // reply > slow => slow (yellow)
	AlertDown     *bool `json:"alert_down,omitempty"`     // action on down
	AlertUp       *bool `json:"alert_up,omitempty"`       // action on recovery
	Webhook       *bool `json:"webhook,omitempty"`        // send webhook
	Browser       *bool `json:"browser,omitempty"`        // browser popup + sound
	MassThreshold *int  `json:"mass_threshold,omitempty"` // >= N down in one window => one merged alert
}

type Eff struct {
	Interval      int  `json:"interval"`
	Retry         int  `json:"retry"`
	FailCount     int  `json:"fail_count"`
	Timeout       int  `json:"timeout"`
	SlowMs        int  `json:"slow_ms"`
	AlertDown     bool `json:"alert_down"`
	AlertUp       bool `json:"alert_up"`
	Webhook       bool `json:"webhook"`
	Browser       bool `json:"browser"`
	MassThreshold int  `json:"mass_threshold"`
}

func defaultEff() Eff {
	return Eff{Interval: 30, Retry: 5, FailCount: 3, Timeout: 2000, SlowMs: 500,
		AlertDown: true, AlertUp: true, Webhook: true, Browser: true, MassThreshold: 5}
}

func (e Eff) merge(s Settings) Eff {
	if s.Interval != nil && *s.Interval > 0 {
		e.Interval = clamp(*s.Interval, 1, 86400)
	}
	if s.Retry != nil && *s.Retry > 0 {
		e.Retry = clamp(*s.Retry, 1, 3600)
	}
	if s.FailCount != nil && *s.FailCount > 0 {
		e.FailCount = clamp(*s.FailCount, 1, 100)
	}
	if s.Timeout != nil && *s.Timeout > 0 {
		e.Timeout = clamp(*s.Timeout, 50, 60000)
	}
	if s.SlowMs != nil && *s.SlowMs > 0 {
		e.SlowMs = *s.SlowMs
	}
	if s.AlertDown != nil {
		e.AlertDown = *s.AlertDown
	}
	if s.AlertUp != nil {
		e.AlertUp = *s.AlertUp
	}
	if s.Webhook != nil {
		e.Webhook = *s.Webhook
	}
	if s.Browser != nil {
		e.Browser = *s.Browser
	}
	if s.MassThreshold != nil && *s.MassThreshold > 0 {
		e.MassThreshold = *s.MassThreshold
	}
	return e
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

type TestOpts struct {
	Expect    string `json:"expect,omitempty"`     // http: "200-399" or "200,301"
	Keyword   string `json:"keyword,omitempty"`    // http: body must contain
	IgnoreTLS bool   `json:"ignore_tls,omitempty"` // http: skip cert verify
}

type Folder struct {
	ID         int64      `json:"id"`
	ParentID   *int64     `json:"parent_id"`
	Name       string     `json:"name"`
	Sort       int        `json:"sort"`
	Paused     bool       `json:"paused"`
	MaintUntil *time.Time `json:"maint_until"`
	Settings   Settings   `json:"settings"`
	// computed
	Eff       Eff    `json:"eff"`
	Path      string `json:"path"`
	pausedEff bool
	maintEff  bool
}

type bucket struct {
	T     int64 // unix seconds of bucket start
	Ok    int32
	Total int32
	Sum   int64
	Max   int32
}

type sample struct {
	T  int64 // unix ms
	Ms int32 // -1 = fail
}

type Test struct {
	ID         int64
	FolderID   int64
	Name       string
	Type       string // icmp | tcp | http
	Target     string
	AssetTag   string
	Project    string
	Brand      string
	Opts       TestOpts
	Settings   Settings
	Paused     bool
	MaintUntil *time.Time

	Status    string
	Since     time.Time
	Msg       string
	ReplyMs   int
	LastCheck time.Time
	fails     int
	next      time.Time
	running   bool
	eff       Eff

	ring    []sample
	ringPos int
	hist    []bucket // finished buckets (ascending), last 24h
	cur     bucket
	ok24    int64
	tot24   int64
}

type TestView struct {
	ID         int64      `json:"id"`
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
	Status     string     `json:"status"`
	Since      time.Time  `json:"since"`
	Msg        string     `json:"msg"`
	Ms         int        `json:"ms"`
	Uptime     float64    `json:"uptime"`
	LastCheck  *time.Time `json:"last_check"`
	Fails      int        `json:"fails"`
}

type StatusChange struct {
	TS       time.Time `json:"ts"`
	TestID   int64     `json:"test_id"`
	TestName string    `json:"test_name"`
	Target   string    `json:"target"`
	FolderID int64     `json:"folder_id"`
	Old      string    `json:"old"`
	New      string    `json:"new"`
	Ms       int       `json:"ms"`
	Msg      string    `json:"msg"`
}
