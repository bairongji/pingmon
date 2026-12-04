package main

import "strings"

// Version is the PingMon release number: vMAJOR.MINOR.PATCH
//   - PATCH +1: bug fixes and small tweaks
//   - MINOR +1 (PATCH = 0): new features
//   - MAJOR +1: big changes or upgrades that need special migration steps
//
// Bump it for every release and add an entry to 版本记录.md. It is shown in the web UI
// (top bar, 系统 page), by `pingmon -v`, and in the startup log.
const Version = "1.2.0"

// BuildTime is set at build time: -ldflags "-X main.BuildTime=2026-11-08_23:50"
// (underscore instead of a space, so it survives shell quoting; shown with a space)
var BuildTime = ""

func buildTime() string { return strings.ReplaceAll(BuildTime, "_", " ") }

func versionString() string {
	if BuildTime == "" {
		return "v" + Version
	}
	return "v" + Version + "（构建 " + buildTime() + "）"
}
