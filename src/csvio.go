package main

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

var headerAlias = map[string]string{
	"文件夹": "folder", "folder": "folder", "path": "folder", "分组": "folder", "路径": "folder",
	"资产标签": "asset_tag", "资产标签号": "asset_tag", "资产编号": "asset_tag", "asset_tag": "asset_tag", "asset": "asset_tag", "标签": "asset_tag",
	"所属项目": "project", "项目": "project", "project": "project",
	"品牌型号": "brand", "品牌": "brand", "型号": "brand", "厂商": "brand", "brand": "brand",
	"名称": "name", "name": "name", "名字": "name", "备注": "name",
	"类型": "type", "type": "type",
	"目标": "target", "target": "target", "地址": "target", "ip": "target", "host": "target", "主机": "target", "url": "target",
	"端口": "port", "port": "port",
	"间隔": "interval", "interval": "interval", "间隔秒": "interval",
	"失败次数": "fail_count", "fail_count": "fail_count",
	"超时": "timeout", "timeout": "timeout", "超时ms": "timeout",
	"慢阈值": "slow_ms", "slow_ms": "slow_ms", "慢阈值ms": "slow_ms",
	"期望状态码": "expect", "expect": "expect",
	"关键字": "keyword", "keyword": "keyword",
	"忽略证书": "ignore_tls", "ignore_tls": "ignore_tls",
	"暂停": "paused", "paused": "paused",
}

type importIn struct {
	FolderID    int64  `json:"folder_id"`
	Text        string `json:"text"`
	DefaultType string `json:"default_type"`
	SkipDup     bool   `json:"skip_dup"`
	DryRun      bool   `json:"dry_run"`
	Mode        string `json:"mode"` // "" / "add" = 新增；"update" = 按目标更新已有测试的资产信息
}

func (a *API) importCSV(w http.ResponseWriter, r *http.Request) {
	var in importIn
	if err := readJSON(r, &in); err != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	e := a.e
	if in.FolderID == 0 {
		in.FolderID = e.rootID
	}
	text := strings.TrimPrefix(in.Text, "\ufeff")
	// allow tab-separated (pasted from Excel)
	delim := ','
	if first, _, _ := strings.Cut(text, "\n"); strings.Count(first, "\t") > strings.Count(first, ",") {
		delim = '\t'
	}
	rd := csv.NewReader(strings.NewReader(text))
	rd.Comma = delim
	rd.FieldsPerRecord = -1
	rd.LazyQuotes = true
	rd.TrimLeadingSpace = true
	recs, err := rd.ReadAll()
	if err != nil {
		fail(w, 400, "CSV 解析失败："+err.Error())
		return
	}
	cols := map[string]int{}
	start := 0
	if len(recs) > 0 {
		for i, h := range recs[0] {
			if k, ok := headerAlias[strings.ToLower(strings.TrimSpace(h))]; ok {
				cols[k] = i
			}
		}
		if _, ok := cols["target"]; ok {
			start = 1
		} else {
			cols = map[string]int{"target": 0, "name": 1}
		}
	}
	get := func(rec []string, k string) string {
		if i, ok := cols[k]; ok && i < len(rec) {
			return strings.TrimSpace(rec[i])
		}
		return ""
	}
	if in.Mode == "update" {
		if start == 0 {
			fail(w, 400, "「按目标更新」需要带表头的 CSV（至少有「目标」列，以及资产标签号 / 所属项目 / 品牌型号 / 名称 中的一列）")
			return
		}
		a.importUpdate(w, r, in, recs, cols, get)
		return
	}
	// existing for dup check
	e.mu.Lock()
	exist := map[string]bool{}
	for _, t := range e.tests {
		exist[fmt.Sprintf("%d|%s|%s", t.FolderID, t.Type, strings.ToLower(t.Target))] = true
	}
	// folder path lookup relative to base folder
	type fkey struct {
		parent int64
		name   string
	}
	byName := map[fkey]int64{}
	for _, f := range e.folders {
		if f.ParentID != nil {
			byName[fkey{*f.ParentID, f.Name}] = f.ID
		}
	}
	e.mu.Unlock()

	var ins []testIn
	errs := []string{}
	skipped := 0
	createdFolders := 0
	for ln := start; ln < len(recs); ln++ {
		rec := recs[ln]
		if len(rec) == 0 || (len(rec) == 1 && strings.TrimSpace(rec[0]) == "") || strings.HasPrefix(strings.TrimSpace(rec[0]), "#") {
			continue
		}
		t := testIn{FolderID: in.FolderID, AssetTag: get(rec, "asset_tag"), Project: get(rec, "project"), Brand: get(rec, "brand"), Name: get(rec, "name"), Type: get(rec, "type"), Target: get(rec, "target")}
		if t.Type == "" {
			t.Type = in.DefaultType
		}
		if p := get(rec, "port"); p != "" && !strings.Contains(t.Target, ":") {
			t.Target += ":" + p
			if t.Type == "" || t.Type == "icmp" {
				t.Type = "tcp"
			}
		}
		if t.Type == "" || (in.DefaultType == "icmp" && get(rec, "type") == "") {
			t.Type = guessType(t.Target)
		}
		t.Opts.Expect = get(rec, "expect")
		t.Opts.Keyword = get(rec, "keyword")
		t.Opts.IgnoreTLS = truthy(get(rec, "ignore_tls"))
		t.Paused = truthy(get(rec, "paused"))
		t.Settings.Interval = optInt(get(rec, "interval"))
		t.Settings.FailCount = optInt(get(rec, "fail_count"))
		t.Settings.Timeout = optInt(get(rec, "timeout"))
		t.Settings.SlowMs = optInt(get(rec, "slow_ms"))
		if err := normalizeTest(&t); err != nil {
			errs = append(errs, fmt.Sprintf("第 %d 行：%s", ln+1, err.Error()))
			continue
		}
		if fp := get(rec, "folder"); fp != "" {
			parent := in.FolderID
			fp = strings.NewReplacer("\\", "/", ">", "/").Replace(fp)
			for _, part := range strings.Split(fp, "/") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				id, ok := byName[fkey{parent, part}]
				if !ok {
					if in.DryRun {
						id = -int64(len(byName) + 1)
					} else {
						f, err := a.insertFolder(r.Context(), parent, part, Settings{})
						if err != nil {
							fail(w, 500, err.Error())
							return
						}
						id = f.ID
					}
					byName[fkey{parent, part}] = id
					createdFolders++
				}
				parent = id
			}
			t.FolderID = parent
		}
		key := fmt.Sprintf("%d|%s|%s", t.FolderID, t.Type, strings.ToLower(t.Target))
		if in.SkipDup && exist[key] {
			skipped++
			continue
		}
		exist[key] = true
		ins = append(ins, t)
	}
	if len(errs) > 50 {
		errs = append(errs[:50], fmt.Sprintf("…… 另有 %d 行错误", len(errs)-50))
	}
	if in.DryRun {
		writeJSON(w, 200, map[string]any{"would_add": len(ins), "skipped": skipped, "errors": errs, "new_folders": createdFolders})
		return
	}
	if len(ins) > 0 {
		if _, err := a.insertTests(r.Context(), ins); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	a.reload()
	writeJSON(w, 200, map[string]any{"added": len(ins), "skipped": skipped, "errors": errs, "new_folders": createdFolders})
}

// importUpdate: match each CSV row to existing tests under the chosen folder and fill in asset_tag / project / brand / name. Only columns that are
// present AND non-empty overwrite; empty cells keep the current value, so an exported sheet with
// some blanks never wipes data. Folders and probe settings are not touched.
// Matching: by target (and by type when the row has one). A row with no type whose target is a bare
// host/IP matches every test on that host (ping, host:port, http://host/...), since an asset tag
// belongs to the device.
func (a *API) importUpdate(w http.ResponseWriter, r *http.Request, in importIn, recs [][]string, cols map[string]int, get func([]string, string) string) {
	fields := []string{"asset_tag", "project", "brand", "name"}
	has := false
	for _, f := range fields {
		if _, ok := cols[f]; ok {
			has = true
		}
	}
	if !has {
		fail(w, 400, "表头里没有可更新的列：资产标签号 / 所属项目 / 品牌型号 / 名称 至少要有一列")
		return
	}
	e := a.e
	type info struct{ tag, project, brand, name string }
	e.mu.Lock()
	sub := e.subtreeLocked(in.FolderID)
	byTarget := map[string][]int64{}
	byHost := map[string][]int64{}
	cur := map[int64]info{}
	for _, t := range e.tests {
		if sub[t.FolderID] {
			k := strings.ToLower(t.Target)
			byTarget[k] = append(byTarget[k], t.ID)
			if h := testHost(t.Type, t.Target); h != "" {
				byHost[h] = append(byHost[h], t.ID)
			}
			cur[t.ID] = info{t.AssetTag, t.Project, t.Brand, t.Name}
		}
	}
	types := map[int64]string{}
	for id := range cur {
		types[id] = e.tests[id].Type
	}
	e.mu.Unlock()

	next := map[int64]info{}
	errs := []string{}
	matchedRows, unmatched := 0, 0
	for ln := 1; ln < len(recs); ln++ {
		rec := recs[ln]
		if len(rec) == 0 || (len(rec) == 1 && strings.TrimSpace(rec[0]) == "") || strings.HasPrefix(strings.TrimSpace(rec[0]), "#") {
			continue
		}
		target := get(rec, "target")
		if target == "" {
			errs = append(errs, fmt.Sprintf("第 %d 行：目标为空", ln+1))
			continue
		}
		if p := get(rec, "port"); p != "" && !strings.Contains(target, ":") {
			target += ":" + p
		}
		typ := strings.ToLower(get(rec, "type"))
		if typ == "ping" {
			typ = "icmp"
		} else if typ == "https" {
			typ = "http"
		}
		// try the target as written, plus its normalized form (e.g. http:// added, port tidied)
		keys := []string{strings.ToLower(target)}
		nt := testIn{Type: typ, Target: target}
		if normalizeTest(&nt) == nil && !strings.EqualFold(nt.Target, target) {
			keys = append(keys, strings.ToLower(nt.Target))
		}
		var ids []int64
		seen := map[int64]bool{}
		lists := [][]int64{}
		for _, k := range keys {
			lists = append(lists, byTarget[k])
		}
		if typ == "" && !strings.ContainsAny(target, ":/") {
			lists = append(lists, byHost[strings.ToLower(target)])
		}
		for _, l := range lists {
			for _, id := range l {
				if !seen[id] && (typ == "" || types[id] == typ) {
					seen[id] = true
					ids = append(ids, id)
				}
			}
		}
		if len(ids) == 0 {
			unmatched++
			errs = append(errs, fmt.Sprintf("第 %d 行：所选文件夹下没有目标为 %s%s 的测试", ln+1, target, map[bool]string{true: "（类型 " + typ + "）", false: ""}[typ != ""]))
			continue
		}
		matchedRows++
		for _, id := range ids {
			v, ok := next[id]
			if !ok {
				v = cur[id]
			}
			if s := get(rec, "asset_tag"); s != "" {
				v.tag = s
			}
			if s := get(rec, "project"); s != "" {
				v.project = s
			}
			if s := get(rec, "brand"); s != "" {
				v.brand = s
			}
			if s := get(rec, "name"); s != "" {
				v.name = s
			}
			next[id] = v
		}
	}
	changed := map[int64]info{}
	for id, v := range next {
		if v != cur[id] {
			changed[id] = v
		}
	}
	unchanged := len(next) - len(changed)
	if len(errs) > 50 {
		errs = append(errs[:50], fmt.Sprintf("…… 另有 %d 行错误", len(errs)-50))
	}
	res := map[string]any{"mode": "update", "matched_rows": matchedRows, "unmatched": unmatched, "unchanged": unchanged, "errors": errs}
	if in.DryRun {
		res["would_update"] = len(changed)
		writeJSON(w, 200, res)
		return
	}
	if len(changed) > 0 {
		tx, err := a.db.Begin(r.Context())
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		defer tx.Rollback(r.Context())
		for id, v := range changed {
			if _, err := tx.Exec(r.Context(), `UPDATE tests SET asset_tag=$2,project=$3,brand=$4,name=$5 WHERE id=$1`, id, v.tag, v.project, v.brand, v.name); err != nil {
				fail(w, 500, err.Error())
				return
			}
		}
		if err := tx.Commit(r.Context()); err != nil {
			fail(w, 500, err.Error())
			return
		}
		e.mu.Lock()
		for id, v := range changed {
			if t := e.tests[id]; t != nil {
				t.AssetTag, t.Project, t.Brand, t.Name = v.tag, v.project, v.brand, v.name
			}
		}
		e.recalcLocked()
		e.mu.Unlock()
		a.reload()
	}
	res["updated"] = len(changed)
	writeJSON(w, 200, res)
}

// testHost: the host/IP a test probes, lower-cased ("" if unknown).
func testHost(typ, target string) string {
	switch typ {
	case "icmp":
		return strings.ToLower(target)
	case "tcp":
		if h, _, err := splitHostPortLoose(target); err == nil {
			return strings.ToLower(strings.Trim(h, "[]"))
		}
	case "http":
		if u, err := url.Parse(target); err == nil {
			return strings.ToLower(u.Hostname())
		}
	}
	return ""
}

func truthy(s string) bool {
	s = strings.ToLower(s)
	return s == "1" || s == "true" || s == "yes" || s == "是" || s == "y"
}

func optInt(s string) *int {
	if s == "" {
		return nil
	}
	v, err := strconv.Atoi(s)
	if err != nil || v <= 0 {
		return nil
	}
	return &v
}

func (a *API) exportCSV(w http.ResponseWriter, r *http.Request) {
	e := a.e
	fid, _ := strconv.ParseInt(r.URL.Query().Get("folder"), 10, 64)
	if fid == 0 {
		fid = e.rootID
	}
	e.mu.Lock()
	sub := e.subtreeLocked(fid)
	base := e.folders[fid]
	type rowT struct {
		path string
		t    *Test
	}
	var rows []rowT
	for _, t := range e.tests {
		if sub[t.FolderID] {
			p := ""
			if f := e.folders[t.FolderID]; f != nil {
				p = f.Path
			}
			rows = append(rows, rowT{p, t})
		}
	}
	e.mu.Unlock()
	// path relative to root (root itself is "")
	_ = base
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].path != rows[j].path {
			return rows[i].path < rows[j].path
		}
		return rows[i].t.ID < rows[j].t.ID
	})
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"pingmon-%s.csv\"", time.Now().Format("20060102-1504")))
	w.Write([]byte("\ufeff"))
	cw := csv.NewWriter(w)
	cw.Write([]string{"文件夹", "资产标签号", "所属项目", "品牌型号", "名称", "类型", "目标", "间隔", "失败次数", "超时", "慢阈值", "期望状态码", "关键字", "忽略证书", "暂停", "当前状态"})
	for _, rr := range rows {
		t := rr.t
		path := rr.path
		if t.FolderID == e.rootID {
			path = ""
		}
		path = strings.ReplaceAll(path, " / ", "/")
		cw.Write([]string{path, t.AssetTag, t.Project, t.Brand, t.Name, t.Type, t.Target, istr(t.Settings.Interval), istr(t.Settings.FailCount), istr(t.Settings.Timeout),
			istr(t.Settings.SlowMs), t.Opts.Expect, t.Opts.Keyword, bstr(t.Opts.IgnoreTLS), bstr(t.Paused), map[string]string{"up": "正常", "down": "掉线", "paused": "暂停"}[t.Status]})
	}
	cw.Flush()
}

func istr(p *int) string {
	if p == nil {
		return ""
	}
	return strconv.Itoa(*p)
}

func bstr(b bool) string {
	if b {
		return "1"
	}
	return ""
}

const importTemplate = `文件夹,资产标签号,所属项目,品牌型号,名称,类型,目标,端口,间隔,失败次数,超时,慢阈值,期望状态码,关键字,忽略证书,暂停
# 说明：以 # 开头的行导入时会自动跳过，可以留着也可以删掉。下面 6 行是示例，请换成你自己的设备。
# 文件夹：用 / 分层，例如 A楼/3F机房。相对于导入时选的文件夹，不存在会自动新建；留空 = 直接放在所选文件夹。
# 资产标签号：设备上贴的资产编号，可留空，可搜索。
# 所属项目：这台设备属于哪个项目（如 智慧园区一期），可留空，可搜索、可排序。
# 品牌型号：设备品牌和型号（如 华为 S5735-L48T4S、戴尔 R740），可留空，可搜索、可排序。
# 类型：icmp(ping) / tcp(端口) / http(网页)。留空会自动识别：http 开头 = http，带端口 = tcp，其余 = icmp。
# 目标：IP 或域名；tcp 可写 IP:端口，或把端口写在「端口」列；http 写完整网址。
# 间隔(秒) / 失败次数(连续几次失败算掉线) / 超时(毫秒) / 慢阈值(毫秒，仅作图表参考线)：留空 = 继承文件夹设置。
# 期望状态码(http，如 200 或 200-399) / 关键字(http 页面必须包含的文字) / 忽略证书(是/否) / 暂停(是/否)：只在需要时填。
A楼/3F机房,ZC-2024-0001,园区一期,华为 CE6881,核心交换机,icmp,10.1.3.1,,,,,,,,,
A楼/3F机房,ZC-2024-0002,园区一期,华为 S5735-L48T4S,接入交换机-01,icmp,10.1.3.11,,,,,,,,,
A楼/3F机房,ZC-2023-0157,园区一期,戴尔 R740,存储服务器SSH,tcp,10.1.3.20,22,,,,,,,,
B楼/1F机房,ZC-2022-0890,园区二期,华三 S6520X,汇聚交换机,,10.2.1.1,,10,5,1000,200,,,,
B楼/1F机房,,园区二期,,数据库,tcp,10.2.1.50:3306,,,,,,,,,
外网服务,,园区二期,,公司官网,http,https://www.example.com,,60,3,5000,1500,200,,否,否
,`

func (a *API) importTemplateCSV(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"pingmon-import-template.csv\"; filename*=UTF-8''PingMon%E5%AF%BC%E5%85%A5%E6%A8%A1%E6%9D%BF.csv")
	w.Write([]byte("\ufeff" + strings.ReplaceAll(importTemplate, "\n", "\r\n")))
}
