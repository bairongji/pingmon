/* PingMon web UI — Vue 3 (global build, no bundler) */
const { createApp, reactive, computed, watch, nextTick } = Vue;

const ST_LABEL = { up: '正常', down: '掉线', paused: '暂停', slow: '正常', unknown: '正常', maint: '暂停' };
const ST_ORDER = { down: 0, slow: 1, unknown: 2, maint: 3, paused: 4, up: 5 };
const SETTING_FIELDS = [
  { k: 'interval', label: '检测间隔', unit: '秒' },
  { k: 'retry', label: '失败后重试间隔', unit: '秒' },
  { k: 'fail_count', label: '连续失败几次算掉线', unit: '次' },
  { k: 'timeout', label: '超时', unit: '毫秒' },
  { k: 'slow_ms', label: '曲线参考线（回复超过即标出）', unit: '毫秒' },
  { k: 'alert_down', label: '掉线时告警', bool: true },
  { k: 'alert_up', label: '恢复时告警', bool: true },
  { k: 'browser', label: '浏览器弹窗 + 声音', bool: true },
  { k: 'webhook', label: '发送 Webhook', bool: true },
  { k: 'mass_threshold', label: '合并告警阈值（同文件夹一轮内 ≥ N 台掉线合并成一条）', unit: '台', folderOnly: true },
];

// columns hidden until the user picks them in 「显示列」 (keeps the table within a 1440px screen)
const DEFAULT_COLHIDE = ['project'];

async function api(method, url, body) {
  const opt = { method, headers: {} };
  if (body !== undefined) { opt.headers['Content-Type'] = 'application/json'; opt.body = JSON.stringify(body); }
  const pre = method === 'GET' && window.__pre && window.__pre[url]; if (pre) delete window.__pre[url];
  const r = await (pre || fetch(url, opt));
  if (r.status === 401 && !url.endsWith('/login')) { S.authed = false; throw new Error('未登录'); }
  const ct = r.headers.get('content-type') || '';
  const data = ct.includes('json') ? await r.json() : await r.text();
  if (!r.ok) throw new Error((data && data.error) || ('HTTP ' + r.status));
  return data;
}

const S = reactive({
  authed: null, colMenu: false, colHide: JSON.parse(localStorage.getItem('pm_colhide') || JSON.stringify(DEFAULT_COLHIDE)), backups: [], bkBusy: '', srvOff: 0, ntp: null, ntpForm: { servers: '', apply_host: false }, ntpBusy: '', view: 'monitor', folders: [], tests: [], loaded: false,
  sideOpen: false, sel: null, includeSub: true, q: '', statusFilter: '', typeFilter: '', sortKey: localStorage.getItem('pm_sort') || 'name', sortDir: +(localStorage.getItem('pm_sortdir') || 1), page: 0, pageSize: 300,
  checked: {}, lastChecked: null, detailId: null, detail: null,
  mob: matchMedia('(max-width:760px)').matches, days: null, barTip: null, dlg: null, toasts: [], conn: false, now: Date.now(), expanded: {},
  sound: localStorage.getItem('pm_sound') !== '0', popup: localStorage.getItem('pm_popup') !== '0', audioOk: false, notifPerm: (window.Notification && Notification.permission) || 'unsupported',
  wallDepth: +(localStorage.getItem('pm_wall_depth') || 1),
  theme: localStorage.getItem('pm_theme') || 'auto', flash: {}, pop: {},
  host: null, hostHist: [], hostTh: { cpu: 90, mem: 90, disk: 90 }, monitor: { monitor_enabled: true }, storage: null, sysForm: null, cleaning: '', cleanRes: null,
  logs: { rows: [], total: 0, folder: '', status: '', q: '', from: '', to: '', page: 0, loading: false },
  alerts: { rows: [], total: 0, q: '', page: 0 },
  report: { rows: [], folder: '', range: '24h', from: '', to: '', sortKey: 'uptime', sortDir: 1, loading: false },
  me: { user: '', role: '', version: '', build: '' }, users: [], uform: { username: '', password: '', role: 'viewer', note: '', msg: '' },
  cfg: null, cfgMsg: '', anchorRes: {}, anchorBusy: false, stats: null, pw: { old: '', new1: '', new2: '', msg: '' },
});
const byId = new Map();

/* ---------- helpers ---------- */
function fmtTime(t) { if (!t) return ''; const d = new Date(t); const p = n => String(n).padStart(2, '0'); return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`; }
const _dayFmt = new Intl.DateTimeFormat('sv-SE', { timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit' });
function barCls(up, downs) { if (up == null) return 'nd'; if (up >= 99.9 && !downs) return 'g'; if (up >= 99) return 'g2'; if (up >= 95) return 'y'; if (up >= 80) return 'o'; return 'r'; }
function durTxt(ms) { const m = Math.round(ms / 60000); if (m < 1) return '不到 1 分钟'; if (m < 60) return m + ' 分钟'; const h = Math.floor(m / 60); if (h < 24) return h + ' 小时 ' + (m % 60) + ' 分'; return Math.floor(h / 24) + ' 天 ' + (h % 24) + ' 小时'; }
function ago(t) {
  if (!t) return ''; const s = Math.max(0, (S.now - new Date(t).getTime()) / 1000);
  if (s < 60) return Math.floor(s) + ' 秒前'; if (s < 3600) return Math.floor(s / 60) + ' 分钟前';
  if (s < 86400) return Math.floor(s / 3600) + ' 小时 ' + Math.floor(s % 3600 / 60) + ' 分前'; return Math.floor(s / 86400) + ' 天前';
}
function dur(sec) { sec = Math.round(sec); if (sec < 60) return sec + ' 秒'; if (sec < 3600) return Math.floor(sec / 60) + ' 分 ' + sec % 60 + ' 秒'; if (sec < 86400) return Math.floor(sec / 3600) + ' 小时 ' + Math.floor(sec % 3600 / 60) + ' 分'; return Math.floor(sec / 86400) + ' 天 ' + Math.floor(sec % 86400 / 3600) + ' 小时'; }
function msTxt(ms) { return ms == null || ms < 0 ? '—' : (ms < 1 ? '<1' : ms) + ' ms'; }
function upTxt(u) { return u == null || u < 0 ? '—' : (u >= 99.995 ? '100' : u.toFixed(2)) + '%'; }
function localInput(d) { const p = n => String(n).padStart(2, '0'); return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`; }

const F = {
  map: computed(() => { const m = {}; for (const f of S.folders) m[f.id] = f; return m; }),
  root: computed(() => S.folders.find(f => f.parent_id == null)),
  children: computed(() => {
    const c = {}; for (const f of S.folders) if (f.parent_id != null) (c[f.parent_id] = c[f.parent_id] || []).push(f);
    for (const k in c) c[k].sort((a, b) => a.sort - b.sort || a.name.localeCompare(b.name, 'zh-CN', { numeric: true }));
    return c;
  }),
};
function depthOf(id) { let d = 0, f = F.map.value[id]; while (f && f.parent_id != null) { d++; f = F.map.value[f.parent_id]; } return d; }
function subtree(id) { const set = new Set([id]); const st = [id]; while (st.length) { const x = st.pop(); for (const c of (F.children.value[x] || [])) { set.add(c.id); st.push(c.id); } } return set; }
function folderPath(id) { const f = F.map.value[id]; return f ? (f.parent_id == null ? f.name : f.path) : ''; }
const folderOptions = computed(() => {
  const out = []; const walk = (f, d) => { out.push({ id: f.id, label: '\u3000'.repeat(d) + f.name }); for (const c of (F.children.value[f.id] || [])) walk(c, d + 1); };
  if (F.root.value) walk(F.root.value, 0); return out;
});

/* counts per folder (subtree aggregated) */
const counts = computed(() => {
  const m = {}; const fm = F.map.value;
  const get = id => m[id] || (m[id] = { total: 0, up: 0, down: 0, slow: 0, unknown: 0, paused: 0, maint: 0, downs: [] });
  for (const t of S.tests) {
    let fid = t.folder_id; let guard = 0;
    while (fid != null && guard++ < 64) { const c = get(fid); c.total++; c[t.status]++; if (t.status === 'down' && c.downs.length < 12) c.downs.push(t.name); const f = fm[fid]; fid = f ? f.parent_id : null; }
  }
  return m;
});
const totals = computed(() => { const r = F.root.value; return (r && counts.value[r.id]) || { total: 0, up: 0, down: 0, slow: 0, unknown: 0, paused: 0, maint: 0 }; });

/* table rows */
const filtered = computed(() => {
  if (S.sel == null) return [];
  const set = S.includeSub ? subtree(S.sel) : new Set([S.sel]);
  const q = S.q.trim().toLowerCase();
  let rows = S.tests.filter(t => set.has(t.folder_id)
    && (!S.statusFilter || t.status === S.statusFilter)
    && (!S.typeFilter || t.type === S.typeFilter)
    && (!q || t.name.toLowerCase().includes(q) || t.target.toLowerCase().includes(q) || (t.asset_tag || '').toLowerCase().includes(q) || (t.project || '').toLowerCase().includes(q) || (t.brand || '').toLowerCase().includes(q) || (t.msg || '').toLowerCase().includes(q)));
  const k = S.sortKey, d = S.sortDir;
  const val = t => k === 'status' ? ST_ORDER[t.status] : k === 'ms' ? (t.ms < 0 ? 1e9 : t.ms) : k === 'uptime' ? (t.uptime < 0 ? 999 : t.uptime)
    : k === 'since' ? -new Date(t.since).getTime() : k === 'folder' ? folderPath(t.folder_id) : (t[k] || '').toString().toLowerCase();
  const nat = new Intl.Collator('zh-CN', { numeric: true, sensitivity: 'base' });
  const byName = (a, b) => nat.compare(a.name, b.name) || nat.compare(a.target, b.target) || (a.id - b.id);
  rows.sort((a, b) => { const x = val(a), y = val(b); const c = typeof x === 'string' ? nat.compare(x, y) : (x < y ? -1 : x > y ? 1 : 0); return c ? c * d : (k === 'name' ? byName(a, b) * d : byName(a, b)); });
  return rows;
});
const COLW_KEY = 'pm_colw';
const colW = reactive((() => { try { return JSON.parse(localStorage.getItem(COLW_KEY) || '{}'); } catch (e) { return {}; } })());
const hasColW = computed(() => Object.keys(colW).length > 0);
const gridStyle = computed(() => { if (!hasColW.value) return null; let sum = 28 + 200; for (const k in colW) sum += colW[k]; return { width: sum + 'px', minWidth: '100%' }; });
function thW(k) { return colW[k] ? { width: colW[k] + 'px' } : null; }
function startResize(ev, k) {
  const th = ev.target.closest('th'); const tbl = th.closest('table');
  if (!hasColW.value) for (const h of tbl.querySelectorAll('th[data-k]')) colW[h.dataset.k] = h.offsetWidth;
  const x0 = ev.clientX, w0 = colW[k] || th.offsetWidth;
  document.body.classList.add('resizing');
  const mv = e => { colW[k] = Math.max(40, Math.round(w0 + e.clientX - x0)); };
  const up = () => { document.removeEventListener('mousemove', mv); document.removeEventListener('mouseup', up); document.body.classList.remove('resizing'); localStorage.setItem(COLW_KEY, JSON.stringify(colW)); };
  document.addEventListener('mousemove', mv); document.addEventListener('mouseup', up);
}
function resetColW() { for (const k in colW) delete colW[k]; localStorage.removeItem(COLW_KEY); }
const COLS = [{ k: 'target', n: '目标' }, { k: 'type', n: '类型' }, { k: 'asset_tag', n: '资产标签' }, { k: 'project', n: '所属项目' }, { k: 'brand', n: '品牌型号' }, { k: 'ms', n: '回复' }, { k: 'uptime', n: '在线率(24h)' }, { k: 'since', n: '最后变化' }, { k: 'folder', n: '文件夹' }, { k: 'msg', n: '信息' }];
function colOn(k) { return S.mob || !S.colHide.includes(k); }
function toggleCol(k) { const h = S.colHide; const i = h.indexOf(k); if (i >= 0) h.splice(i, 1); else h.push(k); localStorage.setItem('pm_colhide', JSON.stringify(h)); }
function resetCols() { S.colHide = [...DEFAULT_COLHIDE]; localStorage.removeItem('pm_colhide'); }
document.addEventListener('click', () => { if (S.colMenu) S.colMenu = false; });
const brandList = computed(() => [...new Set(S.tests.map(t => t.brand).filter(Boolean))].sort((a, b) => a.localeCompare(b, 'zh-CN')));
const projectList = computed(() => [...new Set(S.tests.map(t => t.project).filter(Boolean))].sort((a, b) => a.localeCompare(b, 'zh-CN')));
const bjFmt = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
const bjTime = computed(() => { const d = new Date((S.tick || Date.now()) + (S.srvOff || 0)); return bjFmt.format(d).replace(/\//g, '-'); });
async function syncSrvTime() { try { const t0 = Date.now(); const r = await api('GET', '/api/time'); const t1 = Date.now(); S.srvOff = r.now - (t0 + t1) / 2; } catch (e) { } }
async function loadNtp() { try { S.ntp = await api('GET', '/api/ntp'); S.ntpForm = { servers: S.ntp.settings.servers.join('\n'), apply_host: S.ntp.settings.apply_host }; } catch (e) { } }
async function saveNtp() { S.ntpBusy = '保存中…'; try { S.ntp = await api('PUT', '/api/ntp', { servers: [S.ntpForm.servers], apply_host: S.ntpForm.apply_host }); S.ntpForm.servers = S.ntp.settings.servers.join('\n'); toastInfo('NTP 设置已保存'); } catch (e) { alert(e.message); } S.ntpBusy = ''; }
async function checkNtp() { S.ntpBusy = '检测中…'; try { S.ntp = await api('POST', '/api/ntp/check'); } catch (e) { alert(e.message); } S.ntpBusy = ''; syncSrvTime(); }
function ntpLevel(r) { if (!r.ok) return 'bad'; const a = Math.abs(r.offset_ms); return a < 100 ? 'ok' : a < 1000 ? 'warn' : 'bad'; }
async function loadBackups() { try { S.backups = await api('GET', '/api/backups'); } catch (e) { } }
function exportBackup() { window.location = '/api/backup'; }
async function saveBackupNow() { S.bkBusy = '正在备份…'; try { const r = await api('POST', '/api/backups'); toastInfo('已在服务器保存备份：' + r.name); loadBackups(); } catch (e) { alert(e.message); } S.bkBusy = ''; }
function fmtSize(n) { return n > 1048576 ? (n / 1048576).toFixed(1) + ' MB' : Math.max(1, Math.round(n / 1024)) + ' KB'; }
async function doRestore(q, body) {
  let info;
  try { info = await api('POST', '/api/restore?dry=1' + q, body); } catch (e) { alert('不能恢复：' + e.message); return; }
  const when = info.exported_at ? fmtTime(info.exported_at) : '未知时间';
  if (!confirm(`确定用这个备份恢复？\n\n备份时间：${when}\n文件夹 ${info.folders} 个，监控点 ${info.tests} 个，账号 ${info.users} 个\n\n现在的全部配置（监控点、文件夹、告警设置、账号）会被整体替换。恢复前会自动把当前配置另存一份。恢复后服务会自动重启，大约 5 秒。账号密码按备份里的为准。`)) return;
  S.bkBusy = '正在恢复，服务重启中…';
  try { await api('POST', '/api/restore' + (q ? '?' + q.slice(1) : ''), body); } catch (e) { S.bkBusy = ''; alert(e.message); return; }
  for (let i = 0; i < 60; i++) { await new Promise(r => setTimeout(r, 1000)); try { const r = await fetch('/api/time'); if (r.status === 200 || r.status === 401) break; } catch (e) { } }
  location.reload();
}
function restoreStored(name) { doRestore('&name=' + encodeURIComponent(name)); }
async function restoreUpload(ev) {
  const f = ev.target.files[0]; ev.target.value = ''; if (!f) return;
  let obj; try { obj = JSON.parse(await f.text()); } catch (e) { alert('这个文件不是有效的备份（JSON 格式错误）'); return; }
  doRestore('', obj);
}
const pushAgo = computed(() => { const d = Math.max(0, Math.round(((S.tick || Date.now()) - S.lastPush) / 1000)); return d < 2 ? '刚刚' : d + '秒前'; });
const pageRows = computed(() => filtered.value.slice(S.page * S.pageSize, (S.page + 1) * S.pageSize));
const pageCount = computed(() => Math.max(1, Math.ceil(filtered.value.length / S.pageSize)));
const checkedIds = computed(() => Object.keys(S.checked).filter(k => S.checked[k]).map(Number));
watch(() => [S.sel, S.q, S.statusFilter, S.typeFilter, S.includeSub], () => { S.page = 0; });

/* ---------- data loading ---------- */
async function loadAll() {
  const [folders, tests] = await Promise.all([api('GET', '/api/folders'), api('GET', '/api/tests')]);
  S.folders = folders;
  byId.clear();
  S.tests = tests;
  for (const t of S.tests) byId.set(t.id, t);
  if (S.sel == null || !F.map.value[S.sel]) { const r = F.root.value; S.sel = r ? r.id : null; if (r) S.expanded[r.id] = true; }
  for (const id of Object.keys(S.checked)) if (!byId.has(+id)) delete S.checked[id];
  if (S.detailId && !byId.has(S.detailId)) closeDetail();
  if (!S.gdef) loadGlobalDefaults();
  S.loaded = true;
}
let reloadTimer = null;
function scheduleReload() { clearTimeout(reloadTimer); reloadTimer = setTimeout(() => loadAll().catch(() => { }), 300); }

let es = null, sseEver = false;
function connectSSE() {
  if (es) es.close();
  es = new EventSource('/api/events');
  es.addEventListener('hello', () => { if (!S.conn) { S.conn = true; if (sseEver) scheduleReload(); sseEver = true; } });
  es.addEventListener('tests', ev => {
    const list = JSON.parse(ev.data); S.lastPush = Date.now();
    for (const v of list) {
      const t = byId.get(v.id);
      if (t) { const old = t.status, changed = old !== v.status; Object.assign(t, v); if (changed) { flashRow(v.id, v.status); if (S.detailId === v.id) loadDetail(); } }
      else { S.tests.push(v); byId.set(v.id, S.tests[S.tests.length - 1]); }
    }
  });
  es.addEventListener('reload', scheduleReload);
  es.addEventListener('host', ev => { const h = JSON.parse(ev.data); S.host = h; S.hostHist.push({ t: h.t, cpu: h.cpu, mem: h.mem, disk: h.disk, rx: h.rx, tx: h.tx, load1: h.load1 }); if (S.hostHist.length > 720) S.hostHist.splice(0, S.hostHist.length - 720); });
  es.addEventListener('monitor', ev => { S.monitor = JSON.parse(ev.data); });
  es.addEventListener('alert', ev => onAlert(JSON.parse(ev.data)));
  es.onerror = () => { S.conn = false; if (S.authed) fetch('/api/me').then(r => { if (r.status === 401) { S.authed = false; es.close(); } }); };
}

function flashRow(id, st) {
  const k = st === 'down' ? 'down' : st === 'up' ? 'up' : null; if (!k) return;
  S.flash[id] = k; setTimeout(() => { if (S.flash[id] === k) delete S.flash[id]; }, 2500);
}
/* ---------- theme ---------- */
const mql = window.matchMedia ? matchMedia('(prefers-color-scheme: dark)') : null;
function applyTheme() { const t = S.theme === 'auto' ? (mql && mql.matches ? 'dark' : 'light') : S.theme; document.documentElement.dataset.theme = t; }
if (mql && mql.addEventListener) mql.addEventListener('change', applyTheme);
function cycleTheme() { S.theme = { auto: 'light', light: 'dark', dark: 'auto' }[S.theme] || 'auto'; }
function wallFull() { const el = document.querySelector('.wall'); if (!document.fullscreenElement) el && el.requestFullscreen && el.requestFullscreen(); else document.exitFullscreen(); }
/* ---------- alerts: toast + sound + notification ---------- */
let actx = null;
function enableAudio() { try { actx = actx || new (window.AudioContext || window.webkitAudioContext)(); actx.resume(); S.audioOk = true; } catch (e) { } }
function beep(kind) {
  if (!S.sound || !actx) return;
  const seq = kind.includes('down') ? [[880, 0], [660, .18], [880, .36], [660, .54], [880, .72], [660, .9]] : [[660, 0], [990, .16]];
  const t0 = actx.currentTime + .02;
  for (const [f, dt] of seq) {
    const o = actx.createOscillator(), g = actx.createGain(); o.type = 'square'; o.frequency.value = f;
    g.gain.setValueAtTime(.0001, t0 + dt); g.gain.exponentialRampToValueAtTime(.18, t0 + dt + .01); g.gain.exponentialRampToValueAtTime(.0001, t0 + dt + .16);
    o.connect(g).connect(actx.destination); o.start(t0 + dt); o.stop(t0 + dt + .18);
  }
}
let lastBeep = 0;
function onAlert(a) {
  if (S.popup) {
  S.toasts.unshift({ ...a, key: a.id + '-' + Math.random() });
  if (S.toasts.length > 6) S.toasts.length = 6;
  const keep = a.kind.includes('down') ? 30000 : 8000; const key = S.toasts[0].key;
  setTimeout(() => { const i = S.toasts.findIndex(x => x.key === key); if (i >= 0) S.toasts.splice(i, 1); }, keep);
  }
  if (Date.now() - lastBeep > 1500) { beep(a.kind); lastBeep = Date.now(); }
  if (S.notifPerm === 'granted' && document.hidden) { try { new Notification(a.title, { body: a.body.slice(0, 200), tag: 'pm-' + a.id }); } catch (e) { } }
}
function askNotify() { if (window.Notification) Notification.requestPermission().then(p => S.notifPerm = p); }

/* ---------- detail ---------- */
let detailTimer = null;
async function loadDetail() { if (!S.detailId) return; try { S.detail = await api('GET', `/api/tests/${S.detailId}/history`); } catch (e) { } }
async function loadDays() { const id = S.detailId; if (!id) return; try { const r = await api('GET', `/api/tests/${id}/days?n=30`); if (S.detailId === id) S.days = r.days; } catch (e) { } }
function openDetail(id) { S.detailId = id; S.detail = null; S.days = null; S.barTip = null; loadDetail(); loadDays(); clearInterval(detailTimer); detailTimer = setInterval(loadDetail, 10000); }
function closeDetail() { S.detailId = null; S.detail = null; clearInterval(detailTimer); }

function chartPath(points, w, h, maxV) {
  if (!points.length) return { line: '', fails: [], max: 0 };
  const t0 = points[0].t, t1 = points[points.length - 1].t || t0 + 1; const span = Math.max(1, t1 - t0);
  let max = maxV || Math.max(1, ...points.filter(p => p.v >= 0).map(p => p.v)); max = Math.ceil(max * 1.15);
  let d = ''; const fails = []; let pen = false;
  for (const p of points) {
    const x = ((p.t - t0) / span) * w;
    if (p.v < 0) { fails.push(x); pen = false; continue; }
    const y = h - (p.v / max) * h; d += (pen ? 'L' : 'M') + x.toFixed(1) + ',' + y.toFixed(1); pen = true;
  }
  return { line: d, fails, max };
}

/* ---------- actions ---------- */
async function doBatch(action, extra = {}) {
  const ids = checkedIds.value; if (!ids.length) return;
  if (action === 'delete' && !confirm(`确定删除选中的 ${ids.length} 个测试？状态日志会保留。`)) return;
  try { await api('POST', '/api/tests/batch', { ids, action, ...extra }); if (action === 'delete') S.checked = {}; toastInfo(`已对 ${ids.length} 个测试执行：${{ brand: '设置品牌型号', project: '设置所属项目', delete: '删除', pause: '暂停', resume: '恢复监控', check: '立即检测', move: '移动', maint: '维护', set: '修改设置' }[action]}`); }
  catch (e) { alert(e.message); }
}
function toastInfo(msg) { const key = 'i' + Math.random(); S.toasts.unshift({ key, kind: 'up', title: msg, body: '', info: true }); setTimeout(() => { const i = S.toasts.findIndex(x => x.key === key); if (i >= 0) S.toasts.splice(i, 1); }, 2500); }

const isAdmin = computed(() => S.me.role === 'admin');
function ro() { if (S.me.role === 'admin') return false; toastInfo('只读账号不能修改'); return true; }
function emptySettings() { const s = {}; for (const f of SETTING_FIELDS) s[f.k] = null; return s; }
function settingsForm(src) { const s = emptySettings(); for (const k in s) if (src && src[k] !== undefined && src[k] !== null) s[k] = src[k]; return s; }
function cleanSettings(s) { const o = {}; for (const k in s) if (s[k] !== null && s[k] !== '' && s[k] !== undefined) { const f = SETTING_FIELDS.find(x => x.k === k); o[k] = f.bool ? !!s[k] : +s[k]; } return o; }

function newFolder() { if (ro()) return; const parent = S.sel || F.root.value.id; S.dlg = { type: 'folder', isNew: true, f: { name: '', parent_id: parent, sort: 0, paused: false, maint_until: null, settings: emptySettings() }, err: '' }; }
function editFolder(id) { if (ro()) return;
  const f = F.map.value[id || S.sel]; if (!f) return;
  S.dlg = { type: 'folder', isNew: false, id: f.id, isRoot: f.parent_id == null, f: { name: f.name, parent_id: f.parent_id, sort: f.sort, paused: f.paused, maint_until: f.maint_until ? localInput(new Date(f.maint_until)) : '', settings: settingsForm(f.settings) }, err: '' };
}
async function saveFolder() {
  const d = S.dlg; const f = d.f;
  const body = { name: f.name, parent_id: f.parent_id, sort: +f.sort || 0, paused: f.paused, maint_until: f.maint_until ? new Date(f.maint_until).toISOString() : null, settings: cleanSettings(f.settings) };
  try { const r = d.isNew ? await api('POST', '/api/folders', body) : await api('PUT', '/api/folders/' + d.id, body); S.dlg = null; await loadAll(); if (d.isNew) { S.expanded[body.parent_id] = true; S.sel = r.id; } }
  catch (e) { d.err = e.message; }
}
async function deleteFolder() { if (ro()) return;
  const f = F.map.value[S.sel]; if (!f || f.parent_id == null) return;
  const n = (counts.value[f.id] || {}).total || 0;
  if (!confirm(`删除文件夹「${f.name}」及其所有子文件夹${n ? `和 ${n} 个测试` : ''}？此操作不可撤销。`)) return;
  try { await api('DELETE', '/api/folders/' + f.id); S.sel = f.parent_id; await loadAll(); } catch (e) { alert(e.message); }
}
function newTest() { if (ro()) return; S.dlg = { type: 'test', isNew: true, t: { folder_id: S.sel || F.root.value.id, asset_tag: '', project: '', brand: '', name: '', type: 'icmp', target: '', opts: { expect: '', keyword: '', ignore_tls: false }, settings: emptySettings(), paused: false }, err: '' }; }
function editTest(t) { if (ro()) return; S.dlg = { type: 'test', isNew: false, id: t.id, t: { folder_id: t.folder_id, asset_tag: t.asset_tag || '', project: t.project || '', brand: t.brand || '', name: t.name, type: t.type, target: t.target, opts: { expect: '', keyword: '', ignore_tls: false, ...t.opts }, settings: settingsForm(t.settings), paused: t.paused, maint_until: t.maint_until }, err: '' }; }
async function saveTest() {
  const d = S.dlg; const t = d.t;
  const body = { ...t, settings: cleanSettings(t.settings) };
  try { if (d.isNew) { await api('POST', '/api/tests', body); } else { await api('PUT', '/api/tests/' + d.id, body); } S.dlg = null; await loadAll(); if (S.detailId) loadDetail(); }
  catch (e) { d.err = e.message; }
}
function openImport() { S.dlg = { type: 'import', mode: 'add', folder_id: S.sel || F.root.value.id, text: '', default_type: '', skip_dup: true, preview: null, result: null, err: '', busy: false }; }
function importFile(ev) {
  const f = ev.target.files[0]; if (!f) return;
  const rd = new FileReader();
  rd.onload = () => { // Excel 另存的 CSV 常是 GBK，这里自动识别
    let txt; try { txt = new TextDecoder('utf-8', { fatal: true }).decode(rd.result); } catch (e) { txt = new TextDecoder('gb18030').decode(rd.result); }
    S.dlg.text = txt; S.dlg.preview = null;
  };
  rd.readAsArrayBuffer(f);
}
async function runImport(dry) {
  const d = S.dlg; d.err = ''; d.busy = true;
  try { const r = await api('POST', '/api/import', { folder_id: d.folder_id, text: d.text, default_type: d.default_type, skip_dup: d.skip_dup, dry_run: dry, mode: d.mode }); if (dry) d.preview = r; else { d.result = r; await loadAll(); } }
  catch (e) { d.err = e.message; } finally { d.busy = false; }
}
function exportCSV() { window.location = '/api/export?folder=' + (S.sel || ''); }
function setProject() { const ids = checkedIds.value; if (!ids.length) return; const v = prompt(`给选中的 ${ids.length} 个监控点设置「所属项目」（留空 = 清除）`, ''); if (v === null) return; doBatch('project', { project: v.trim() }); }
function setBrand() { const ids = checkedIds.value; if (!ids.length) return; const v = prompt(`给选中的 ${ids.length} 个监控点设置「品牌型号」（留空 = 清除）`, ''); if (v === null) return; doBatch('brand', { brand: v.trim() }); }
function openMove() { S.dlg = { type: 'move', folder_id: S.sel }; }
function openMaint() { S.dlg = { type: 'maint', hours: 2, until: localInput(new Date(Date.now() + 2 * 3600e3)) }; }
function setMaintHours(h) { S.dlg.until = localInput(new Date(Date.now() + h * 3600e3)); }
async function checkNow(id) { await api('POST', '/api/tests/batch', { ids: [id], action: 'check' }).catch(e => alert(e.message)); toastInfo('已安排立即检测'); setTimeout(loadDetail, 2500); }
function openBatchSet() { const s = emptySettings(); const on = {}; for (const f of SETTING_FIELDS) { on[f.k] = false; s[f.k] = f.bool ? true : ''; } S.dlg = { type: 'batchset', s, on, inherit: {} }; }
async function runBatchSet() {
  const d = S.dlg; const patch = {};
  for (const f of SETTING_FIELDS) if (d.on[f.k]) patch[f.k] = d.inherit[f.k] ? null : (f.bool ? !!d.s[f.k] : (+d.s[f.k] || null));
  if (!Object.keys(patch).length) { alert('请勾选要修改的项目'); return; }
  await doBatch('set', { patch }); S.dlg = null;
}

function toggleCheck(t, ev) {
  if (ev && ev.shiftKey && S.lastChecked != null) {
    const rows = pageRows.value; const a = rows.findIndex(r => r.id === S.lastChecked), b = rows.findIndex(r => r.id === t.id);
    if (a >= 0 && b >= 0) { const [x, y] = a < b ? [a, b] : [b, a]; const v = !S.checked[t.id]; for (let i = x; i <= y; i++) S.checked[rows[i].id] = v; S.lastChecked = t.id; return; }
  }
  S.checked[t.id] = !S.checked[t.id]; S.lastChecked = t.id;
}
const allChecked = computed(() => pageRows.value.length > 0 && pageRows.value.every(t => S.checked[t.id]));
function toggleAll() { const v = !allChecked.value; for (const t of pageRows.value) S.checked[t.id] = v; }
function sortBy(k) { if (S.sortKey === k) S.sortDir = -S.sortDir; else { S.sortKey = k; S.sortDir = 1; } localStorage.setItem('pm_sort', S.sortKey); localStorage.setItem('pm_sortdir', S.sortDir); }

/* ---------- other pages ---------- */
async function loadLogs() {
  const L = S.logs; L.loading = true;
  const p = new URLSearchParams({ limit: 200, offset: L.page * 200 });
  if (L.folder) p.set('folder', L.folder); if (L.status) p.set('status', L.status); if (L.q) p.set('q', L.q);
  if (L.from) p.set('from', new Date(L.from).toISOString()); if (L.to) p.set('to', new Date(L.to).toISOString());
  try { const r = await api('GET', '/api/logs?' + p); L.rows = r.rows; L.total = r.total; } finally { L.loading = false; }
}
async function loadAlerts() { const A = S.alerts; const r = await api('GET', `/api/alerts?limit=200&offset=${A.page * 200}&q=${encodeURIComponent(A.q)}`); A.rows = r.rows; A.total = r.total; }
async function loadReport() {
  const R = S.report; R.loading = true; const p = new URLSearchParams();
  if (R.folder) p.set('folder', R.folder);
  let from, to = new Date();
  if (R.range === 'custom') { from = R.from ? new Date(R.from) : new Date(Date.now() - 864e5); to = R.to ? new Date(R.to) : new Date(); }
  else from = new Date(Date.now() - { '1h': 3600e3, '24h': 864e5, '7d': 7 * 864e5, '30d': 30 * 864e5 }[R.range]);
  p.set('from', from.toISOString()); p.set('to', to.toISOString());
  try { const r = await api('GET', '/api/report?' + p); R.rows = r.rows; } finally { R.loading = false; }
}
const reportRows = computed(() => {
  const R = S.report, k = R.sortKey, d = R.sortDir;
  const v = r => k === 'uptime' ? (r.uptime < 0 ? 999 : r.uptime) : typeof r[k] === 'string' ? r[k].toLowerCase() : r[k];
  return [...R.rows].sort((a, b) => { const x = v(a), y = v(b); return (x < y ? -1 : x > y ? 1 : 0) * d; });
});
const reportSummary = computed(() => {
  const rs = S.report.rows.filter(r => r.uptime >= 0); if (!rs.length) return null;
  return { n: S.report.rows.length, avg: rs.reduce((a, r) => a + r.uptime, 0) / rs.length, outages: S.report.rows.reduce((a, r) => a + r.outages, 0), full: rs.filter(r => r.uptime >= 99.995).length };
});
function reportSort(k) { const R = S.report; if (R.sortKey === k) R.sortDir = -R.sortDir; else { R.sortKey = k; R.sortDir = k === 'uptime' ? 1 : -1; } }
function exportReport() {
  const head = ['名称', '类型', '目标', '文件夹', '在线率%', '检测次数', '平均ms', '最大ms', '掉线次数', '掉线时长秒', '当前状态'];
  const esc = s => '"' + String(s).replace(/"/g, '""') + '"';
  const lines = [head.join(',')].concat(reportRows.value.map(r => [r.name, r.type, r.target, r.folder, r.uptime < 0 ? '' : r.uptime.toFixed(3), r.checks, r.uptime > 0 ? r.avg_ms.toFixed(1) : '', r.uptime > 0 ? r.max_ms : '', r.outages, Math.round(r.down_secs), ST_LABEL[r.status]].map(esc).join(',')));
  const blob = new Blob(['\ufeff' + lines.join('\n')], { type: 'text/csv' }); const a = document.createElement('a'); a.href = URL.createObjectURL(blob); a.download = 'pingmon-report.csv'; a.click();
}
async function loadMe() { S.me = await api('GET', '/api/me'); }
async function loadUsers() { try { S.users = await api('GET', '/api/users'); } catch (e) { } }
async function addUser() {
  const U = S.uform; U.msg = '';
  try { await api('POST', '/api/users', { username: U.username, password: U.password, role: U.role, note: U.note }); U.msg = `已创建 ${U.username}`; U.username = ''; U.password = ''; U.note = ''; await loadUsers(); } catch (e) { U.msg = e.message; }
}
function genPw() { const c = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789'; const a = new Uint32Array(12); crypto.getRandomValues(a); S.uform.password = Array.from(a, x => c[x % c.length]).join(''); }
async function setUserRole(u, role) { try { await api('PUT', '/api/users/' + u.id, { role }); } catch (e) { alert(e.message); } await loadUsers(); }
async function resetUserPw(u) { const pw = prompt(`给 ${u.username} 设新密码（至少 8 位）`); if (!pw) return; try { await api('PUT', '/api/users/' + u.id, { password: pw }); toastInfo(`${u.username} 的密码已修改`); } catch (e) { alert(e.message); } }
async function delUser(u) { if (!confirm(`删除账号 ${u.username}？`)) return; try { await api('DELETE', '/api/users/' + u.id); } catch (e) { alert(e.message); } await loadUsers(); }
function loadGlobalDefaults() { const r = F.root.value; S.gdef = r ? settingsForm(r.settings) : null; }
async function saveGlobalDefaults() { const r = F.root.value; if (!r || !S.gdef) return;
  for (const f of SETTING_FIELDS) if (!f.bool && S.gdef[f.k] !== null && !(S.gdef[f.k] >= 1)) { S.gdefMsg = f.label + ' 要填大于 0 的数，或留空'; return; }
  try { await api('PUT', '/api/folders/' + r.id, { name: r.name, parent_id: r.parent_id, sort: r.sort || 0, paused: r.paused, maint_until: r.maint_until || null, settings: cleanSettings(S.gdef) }); await loadAll(); loadGlobalDefaults(); S.gdefMsg = '已保存，所有留空的监控点马上按新值检测'; } catch (e) { S.gdefMsg = e.message; }
  setTimeout(() => S.gdefMsg = '', 4000); }
// self_anchors is edited as exactly 4 boxes; the server drops empty ones
function padCfg(c) { const a = (c.self_anchors || []).slice(0, 4); while (a.length < 4) a.push(''); c.self_anchors = a; return c; }
async function loadCfg() { S.cfg = padCfg(await api('GET', '/api/config')); }
async function saveCfg() { try { S.cfg = padCfg(await api('PUT', '/api/config', S.cfg)); S.cfgMsg = '已保存'; } catch (e) { S.cfgMsg = e.message; } setTimeout(() => S.cfgMsg = '', 3000); }
async function testAnchors() {
  S.anchorBusy = true; S.anchorRes = {};
  try { const rs = await api('POST', '/api/config/test-anchors', { self_anchors: S.cfg.self_anchors }); const m = {}; rs.forEach(r => m[r.ip] = r); S.anchorRes = m; }
  catch (e) { alert(e.message); }
  S.anchorBusy = false;
}
function anchorTxt(x) { const r = S.anchorRes[(x || '').trim()]; if (!r) return ''; return r.ok ? '✓ ' + Math.round(r.ms) + ' ms' : '✗ ' + (r.err || '不通'); }
async function testHook() { S.cfgMsg = '发送中…'; try { await api('POST', '/api/config/test-webhook', S.cfg); S.cfgMsg = '测试消息已发送成功'; } catch (e) { S.cfgMsg = e.message; } }
async function loadHost() { try { const r = await api('GET', '/api/host?history=1'); S.host = r.host; S.hostHist = r.history || []; S.hostTh = r.thresholds; S.monitor = { monitor_enabled: r.monitor_enabled, disabled_at: r.disabled_at, disabled_by: r.disabled_by }; } catch (e) { } }
async function loadStorage() { try { S.storage = await api('GET', '/api/storage'); S.sysForm = { ...S.storage.settings }; } catch (e) { toastInfo(e.message); } }
async function setMonitor(on) {
  if (ro()) return;
  if (!on && !confirm('确定关闭全局监控？\n关闭后所有目标停止检测、不再告警，直到重新开启。')) return;
  try { await api('PUT', '/api/monitor', { enabled: on }); await loadHost(); toastInfo(on ? '全局监控已开启，正在重新检测全部目标' : '全局监控已关闭'); } catch (e) { alert(e.message); }
}
async function saveSys() {
  if (ro()) return;
  try { const r = await api('PUT', '/api/sys', { ...S.sysForm, host_cpu: +S.sysForm.host_cpu, host_mem: +S.sysForm.host_mem, host_disk: +S.sysForm.host_disk, log_days: +S.sysForm.log_days, detail_days: +S.sysForm.detail_days, hourly_days: +S.sysForm.hourly_days, alert_days: +S.sysForm.alert_days }); S.sysForm = { ...r }; S.hostTh = { cpu: r.host_cpu, mem: r.host_mem, disk: r.host_disk }; toastInfo('已保存'); loadStorage(); } catch (e) { alert(e.message); }
}
async function runCleanup(full) {
  if (ro()) return;
  if (full && !confirm('深度压缩会把数据表重写一遍，把空间真正还给硬盘。\n数据量大时可能要几分钟，期间检测照常，但结果写库会稍晚一点。继续？')) return;
  S.cleaning = full ? 'full' : 'quick'; S.cleanRes = null;
  try { S.cleanRes = await api('POST', '/api/storage/cleanup' + (full ? '?full=1' : '')); await loadStorage(); } catch (e) { alert(e.message); } finally { S.cleaning = ''; }
}
function fmtBytes(b) { if (b == null) return '—'; const u = ['B', 'KB', 'MB', 'GB', 'TB']; let i = 0; b = +b; while (Math.abs(b) >= 1024 && i < 4) { b /= 1024; i++; } return (i ? b.toFixed(b < 10 ? 2 : 1) : b) + ' ' + u[i]; }
function fmtBps(b) { if (!b) return '0 bps'; const u = ['bps', 'Kbps', 'Mbps', 'Gbps']; let i = 0; while (b >= 1000 && i < 3) { b /= 1000; i++; } return b.toFixed(b < 10 ? 2 : 1) + ' ' + u[i]; }
function fmtNum(n) { return n == null ? '—' : Number(n).toLocaleString('zh-CN'); }
function lvl(v, th) { return v >= th ? 'bad' : v >= th * 0.8 ? 'warn' : 'ok'; }
async function loadStats() { try { S.stats = await api('GET', '/api/stats'); } catch (e) { } }
async function changePw() {
  const P = S.pw; P.msg = '';
  if (P.new1 !== P.new2) { P.msg = '两次输入的新密码不一致'; return; }
  try { await api('POST', '/api/password', { old: P.old, new: P.new1 }); P.msg = '密码已修改，请重新登录'; setTimeout(() => { S.authed = false; }, 1200); } catch (e) { P.msg = e.message; }
}
function gotoView(v) {
  S.view = v;
  if (v === 'logs') loadLogs(); if (v === 'alerts') loadAlerts(); if (v === 'report') loadReport(); if (v === 'settings') { if (isAdmin.value) { loadCfg(); loadUsers(); loadGlobalDefaults(); loadBackups(); } loadStats(); } if (v === 'system') { loadHost(); loadStorage(); loadNtp(); }
}
function wallClick(fid) { S.view = 'monitor'; S.sel = fid; let f = F.map.value[fid]; while (f) { S.expanded[f.id] = true; f = F.map.value[f.parent_id]; } S.statusFilter = (counts.value[fid] || {}).down ? 'down' : ''; }
function pillClick(st) { S.view = 'monitor'; S.sel = F.root.value.id; S.includeSub = true; S.statusFilter = S.statusFilter === st ? '' : st; }

const wallTiles = computed(() => {
  const depth = S.wallDepth; const out = [];
  for (const f of S.folders) {
    if (f.parent_id == null) continue;
    const dd = depthOf(f.id);
    const hasKids = (F.children.value[f.id] || []).length > 0;
    if (dd === depth || (dd < depth && !hasKids)) { const c = counts.value[f.id]; if (c && c.total) out.push({ f, c, path: f.path }); }
  }
  // tests directly under root
  out.sort((a, b) => (b.c.down > 0) - (a.c.down > 0) || a.path.localeCompare(b.path, 'zh-CN', { numeric: true }));
  return out;
});
const maxDepth = computed(() => { let m = 1; for (const f of S.folders) m = Math.max(m, depthOf(f.id)); return m; });
watch(() => S.wallDepth, v => localStorage.setItem('pm_wall_depth', v));
watch(() => S.theme, v => { localStorage.setItem('pm_theme', v); applyTheme(); }, { immediate: true });
watch(() => S.sel, () => { S.sideOpen = false; });
for (const k of ['up', 'down', 'paused']) watch(() => totals.value[k], (n, o) => { if (o !== undefined && n !== o) { S.pop[k] = true; setTimeout(() => { S.pop[k] = false; }, 500); } });
matchMedia('(max-width:760px)').addEventListener('change', e => { S.mob = e.matches; });
watch(() => S.popup, v => { localStorage.setItem('pm_popup', v ? '1' : '0'); if (!v) S.toasts = S.toasts.filter(t => t.info); });
watch(() => S.sound, v => { localStorage.setItem('pm_sound', v ? '1' : '0'); if (v) enableAudio(); });
watch(() => totals.value.down, n => { document.title = (n ? `(${n} 掉线) ` : '') + 'PingMon 主机监控'; });

/* ---------- components ---------- */
const TreeNode = {
  name: 'TreeNode', props: ['f', 'depth'],
  setup() { return { S, counts, F }; },
  template: `
  <div>
    <div class="tn" :class="{on:S.sel===f.id}" :style="{paddingLeft:(depth*14+4)+'px'}" @click="S.sel=f.id" @dblclick="$root.editFolder(f.id)">
      <span class="tw" @click.stop="S.expanded[f.id]=!S.expanded[f.id]">{{ (F.children.value[f.id]||[]).length ? (S.expanded[f.id]?'▼':'▶') : '' }}</span>
      <span class="ficw" :class="{fbad:(counts[f.id]||{}).down}"><svg v-if="depth===0" class="fic root" viewBox="0 0 20 20"><rect x="2.5" y="3" width="15" height="4.2" rx="1.2"/><rect x="2.5" y="8.4" width="15" height="4.2" rx="1.2"/><rect x="2.5" y="13.8" width="15" height="4.2" rx="1.2"/><circle cx="5" cy="5.1" r=".9" class="led"/><circle cx="5" cy="10.5" r=".9" class="led"/><circle cx="5" cy="15.9" r=".9" class="led"/></svg><svg v-else class="fic" viewBox="0 0 20 20"><path d="M2 5.5A1.5 1.5 0 0 1 3.5 4h4.1c.4 0 .8.16 1.06.44L10 5.8h6.5A1.5 1.5 0 0 1 18 7.3v7.2a1.5 1.5 0 0 1-1.5 1.5h-13A1.5 1.5 0 0 1 2 14.5z"/></svg></span>
      <span class="nm" :title="f.path">{{ f.name }}</span>
      <span v-if="f.paused" class="flag">⏸</span><span v-else-if="f.maint_until && new Date(f.maint_until)>new Date()" class="flag">🔧</span>
      <span v-if="(counts[f.id]||{}).down" class="bad">{{ counts[f.id].down }}</span>
      <span class="cnt">{{ (counts[f.id]||{}).total||0 }}</span>
    </div>
    <template v-if="S.expanded[f.id]">
      <tree-node v-for="c in (F.children.value[f.id]||[])" :key="c.id" :f="c" :depth="depth+1"></tree-node>
    </template>
  </div>`,
};

const BUILTIN_EFF = { interval: 30, retry: 5, fail_count: 3, timeout: 2000, slow_ms: 500, alert_down: true, alert_up: true, webhook: true, browser: true, mass_threshold: 5 };
const SettingsEditor = {
  props: ['model', 'parentEff', 'isRoot', 'forTest'],
  setup(props) {
    const def = k => { const p = props.parentEff || BUILTIN_EFF; return p[k]; };
    const isSet = k => props.model[k] !== null && props.model[k] !== '' && props.model[k] !== undefined;
    const onNum = (k, v) => { props.model[k] = v === '' ? null : +v; };
    const onBool = (k, v) => { props.model[k] = v === '' ? null : v === '1'; };
    return { SETTING_FIELDS, def, isSet, onNum, onBool };
  },
  template: `
  <div class="sets">
    <div class="row hdr"><div>设置项</div><div>值（留空 = {{ isRoot ? '系统内置值' : '用默认值' }}）</div><div></div></div>
    <template v-for="f in SETTING_FIELDS" :key="f.k">
      <div class="row" v-if="!(forTest && f.folderOnly)" :class="{inh: !isSet(f.k)}">
        <div>{{ f.label }}</div>
        <div class="val">
          <select v-if="f.bool" class="inp" style="width:130px" :value="isSet(f.k) ? (model[f.k] ? '1' : '0') : ''" @change="onBool(f.k, $event.target.value)">
            <option value="">默认（{{ def(f.k) ? '开' : '关' }}）</option><option value="1">开</option><option value="0">关</option>
          </select>
          <template v-else><input class="inp" style="width:96px" type="number" min="1" :placeholder="'默认 ' + def(f.k)" :value="isSet(f.k) ? model[f.k] : ''" @input="onNum(f.k, $event.target.value)"> <span class="hint">{{ f.unit }}</span></template>
        </div>
        <div v-if="isRoot"></div><div v-else><span v-if="isSet(f.k)" class="ovr" title="清空，改回默认" @click="model[f.k]=null">已改 ↺</span><span v-else class="hint">默认</span></div>
      </div>
    </template>
  </div>`,
};

// line icons (24x24, stroke = currentColor), replacing emoji in the top bar
const ICONS = {
  msg: '<path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/>',
  bell: '<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/>',
  belloff: '<path d="M8.7 3A6 6 0 0 1 18 8a21.3 21.3 0 0 0 .6 5"/><path d="M17 17H3s3-2 3-9a4.67 4.67 0 0 1 .3-1.7"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/><path d="m2 2 20 20"/>',
  auto: '<circle cx="12" cy="12" r="9"/><path d="M12 3v18a9 9 0 0 0 0-18z" fill="currentColor"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41"/>',
  moon: '<path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9z"/>',
  logout: '<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/>',
  max: '<path d="M8 3H5a2 2 0 0 0-2 2v3M21 8V5a2 2 0 0 0-2-2h-3M3 16v3a2 2 0 0 0 2 2h3M16 21h3a2 2 0 0 0 2-2v-3"/>',
};
const Icon = {
  props: { n: String, s: { type: [Number, String], default: 18 } },
  template: `<svg class="ico" :width="s" :height="s" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" v-html="ICONS[n] || ''"></svg>`,
  setup() { return { ICONS }; },
};

const LineChart = {
  props: ['points', 'slow', 'h'],
  setup(props) {
    const W = 600; const H = computed(() => props.h || 110);
    const c = computed(() => chartPath(props.points, W, H.value));
    const slowY = computed(() => c.value.max && props.slow && props.slow < c.value.max ? H.value - (props.slow / c.value.max) * H.value : null);
    return { W, H, c, slowY };
  },
  template: `
  <div v-if="!points || !points.length" class="chart chart-empty" :style="{height:H+'px'}">暂无数据</div>
  <svg v-else class="chart" :viewBox="'0 0 '+W+' '+H" preserveAspectRatio="none" :style="{height:H+'px'}">
    <rect x="0" y="0" :width="W" :height="H" fill="var(--chart)"/>
    <line v-if="slowY!=null" x1="0" :x2="W" :y1="slowY" :y2="slowY" stroke="#e3a008" stroke-dasharray="4 4" stroke-width="1"/>
    <line v-for="x in c.fails" :x1="x" :x2="x" y1="0" :y2="H" stroke="#d93025" stroke-opacity=".55" stroke-width="2"/>
    <path :d="c.line" fill="none" stroke="var(--accent)" stroke-width="1.6" vector-effect="non-scaling-stroke"/>
    <text x="4" y="12" font-size="11" fill="var(--muted)">{{ c.max }} ms</text>
  </svg>`,
};

const SparkChart = {
  props: ['series', 'max', 'h', 'unit', 'fmt'],
  setup(props) {
    const W = 600; const H = computed(() => props.h || 90);
    const paths = computed(() => {
      const ser = props.series || []; let mx = props.max || 0;
      if (!props.max) for (const s of ser) for (const p of s.pts) if (p.v > mx) mx = p.v;
      if (!mx) mx = 1;
      let t0 = Infinity, t1 = -Infinity; for (const s of ser) for (const p of s.pts) { if (p.t < t0) t0 = p.t; if (p.t > t1) t1 = p.t; }
      const span = Math.max(1, t1 - t0);
      return { mx, list: ser.map(s => { const pts = s.pts.map(p => [((p.t - t0) / span) * W, H.value - (p.v / mx) * (H.value - 4) - 2]); const line = pts.map((q, i) => (i ? 'L' : 'M') + q[0].toFixed(1) + ' ' + q[1].toFixed(1)).join(''); return { ...s, line, area: pts.length ? line + 'L' + W + ' ' + H.value + 'L0 ' + H.value + 'Z' : '' }; }) };
    });
    return { W, H, paths };
  },
  template: `
  <svg class="chart" :viewBox="'0 0 '+W+' '+H" preserveAspectRatio="none" :style="{height:H+'px'}">
    <rect x="0" y="0" :width="W" :height="H" fill="var(--chart)"/>
    <template v-for="s in paths.list"><path :d="s.area" :fill="s.color" fill-opacity=".12"/><path :d="s.line" fill="none" :stroke="s.color" stroke-width="1.6" vector-effect="non-scaling-stroke"/></template>
    <text x="4" y="12" font-size="11" fill="var(--muted)">{{ fmt ? fmt(paths.mx) : paths.mx + (unit||'') }}</text>
  </svg>`,
};

const App = {
  components: { TreeNode, SettingsEditor, LineChart, SparkChart, Icon },
  setup() {
    const login = reactive({ u: 'admin', p: '', err: '', busy: false });
    async function doLogin() {
      login.busy = true; login.err = '';
      try { await api('POST', '/api/login', { username: login.u, password: login.p }); sseEver = false; connectSSE(); const all = loadAll(); all.catch(() => { }); await loadMe(); S.authed = true; enableAudio(); await all; loadHost(); syncSrvTime(); }
      catch (e) { login.err = e.message; } finally { login.busy = false; }
    }
    async function logout() { await api('POST', '/api/logout').catch(() => { }); if (es) es.close(); S.authed = false; }
    const parentEffForFolder = computed(() => { const d = S.dlg; if (!d || d.type !== 'folder') return null; const p = F.map.value[d.f.parent_id]; return p ? p.eff : null; });
    const parentEffForTest = computed(() => { const d = S.dlg; if (!d || d.type !== 'test') return null; const p = F.map.value[d.t.folder_id]; return p ? p.eff : null; });
    const hostSeries = computed(() => { const h = S.hostHist; return {
      cpu: [{ color: '#4c8dff', pts: h.map(p => ({ t: p.t, v: p.cpu })) }, { color: '#a855f7', pts: h.map(p => ({ t: p.t, v: p.mem })) }],
      net: [{ color: '#2fbf62', pts: h.map(p => ({ t: p.t, v: p.rx })) }, { color: '#f59e0b', pts: h.map(p => ({ t: p.t, v: p.tx })) }] }; });
    const detailTest = computed(() => S.detailId ? byId.get(S.detailId) : null);
    const dayBars = computed(() => {
      const m = {}; for (const d of (S.days || [])) m[d.day] = d;
      const out = []; let ok = 0, tot = 0, downs = 0;
      const N = 30; for (let i = N - 1; i >= 0; i--) {
        const k = _dayFmt.format(new Date(Date.now() - i * 86400000)); const d = m[k];
        const up = d && d.total ? d.ok * 100 / d.total : null;
        if (d) { ok += d.ok; tot += d.total; downs += d.downs; }
        out.push({ k, label: k, up, downs: d ? d.downs : 0, cls: barCls(up, d && d.downs) });
      }
      return { bars: out, n: N, up: tot ? ok * 100 / tot : null, downs, loaded: !!S.days };
    });
    const hourBars = computed(() => {
      const bs = S.detail ? S.detail.buckets : []; const now = Date.now(); const h0 = Math.floor(now / 3600000) - 23;
      const acc = Array.from({ length: 24 }, (_, i) => ({ ok: 0, tot: 0, h: (h0 + i) * 3600000 }));
      for (const b of bs) { const i = Math.floor(b.t / 3600000) - h0; if (i >= 0 && i < 24) { acc[i].ok += b.up * b.total / 100; acc[i].tot += b.total; } }
      let ok = 0, tot = 0;
      const bars = acc.map(a => { ok += a.ok; tot += a.tot; const up = a.tot ? a.ok * 100 / a.tot : null; const d = new Date(a.h); const hh = String(d.getHours()).padStart(2, '0'); return { k: 'h' + a.h, label: `${d.getMonth() + 1}月${d.getDate()}日 ${hh}:00–${hh}:59`, up, downs: 0, cls: barCls(up, 0) }; });
      return { bars, up: tot ? ok * 100 / tot : null };
    });
    const logRows = computed(() => { const ls = ((S.detail && S.detail.logs) || []).filter(l => ST_LABEL[l.old] !== ST_LABEL[l.new]); return ls.map((l, i) => ({ ...l, dur: (i === 0 ? S.now : new Date(ls[i - 1].ts).getTime()) - new Date(l.ts).getTime(), cur: i === 0 })); });
    const samplePts = computed(() => (S.detail ? S.detail.samples : []).map(s => ({ t: s.t, v: s.ms })));
    const bucketPts = computed(() => (S.detail ? S.detail.buckets : []).map(b => ({ t: b.t, v: b.up < 100 && b.avg === 0 ? -1 : b.avg })));
    const folderMoveOptions = computed(() => { const d = S.dlg; if (!d || d.type !== 'folder' || d.isNew) return folderOptions.value; const bad = subtree(d.id); return folderOptions.value.filter(o => !bad.has(o.id)); });
    return {
      S, F, ST_LABEL, SETTING_FIELDS, counts, totals, filtered, pageRows, pageCount, checkedIds, folderOptions, folderMoveOptions, allChecked, wallTiles, maxDepth, reportRows, reportSummary,
      login, doLogin, logout, parentEffForFolder, parentEffForTest, detailTest, samplePts, bucketPts, dayBars, hourBars, logRows, durTxt,
      fmtTime, ago, dur, msTxt, upTxt, folderPath, newFolder, editFolder, saveFolder, saveGlobalDefaults, pushAgo, exportBackup, saveBackupNow, fmtSize, restoreStored, restoreUpload, bjTime, saveNtp, checkNtp, ntpLevel, projectList, setProject, brandList, setBrand, COLS, colOn, toggleCol, resetCols, resetColW, hasColW, gridStyle, thW, startResize, deleteFolder, newTest, editTest, saveTest,
      openImport, importFile, runImport, exportCSV, openMove, openMaint, setMaintHours, checkNow, openBatchSet, runBatchSet, doBatch, toggleCheck, toggleAll, sortBy,
      openDetail, closeDetail, gotoView, wallClick, pillClick, loadLogs, loadAlerts, loadReport, reportSort, exportReport, saveCfg, testHook, testAnchors, anchorTxt, loadStats, changePw,
      enableAudio, askNotify, beep, isAdmin, cycleTheme, wallFull, loadHost, loadStorage, setMonitor, saveSys, runCleanup, fmtBytes, fmtBps, fmtNum, lvl, hostSeries, addUser, genPw, setUserRole, resetUserPw, delUser,
    };
  },
  template: `
<div v-if="S.authed===false" class="login">
  <form class="box" @submit.prevent="doLogin">
    <h2>PingMon 主机监控</h2>
    <div class="muted">请登录</div>
    <input class="inp" v-model="login.u" placeholder="用户名" autocomplete="username">
    <input class="inp" v-model="login.p" type="password" placeholder="密码" autocomplete="current-password" autofocus>
    <div class="err" style="margin-top:8px">{{ login.err }}</div>
    <button class="btn pri" :disabled="login.busy">{{ login.busy ? '登录中…' : '登录' }}</button>
  </form>
</div>
<div v-else-if="S.authed" class="app" @click.capture="!S.audioOk && enableAudio()">
  <div class="top">
    <div class="brand" :class="{bad: totals.down>0}" :title="S.me.version ? 'PingMon v' + S.me.version + (S.me.build ? '（构建 ' + S.me.build + '）' : '') : ''"><i></i>PingMon<small class="ver deskonly" v-if="S.me.version">v{{ S.me.version }}</small></div>
    <div class="nav">
      <a :class="{on:S.view==='monitor'}" @click="gotoView('monitor')">监控</a>
      <a :class="{on:S.view==='wall'}" @click="gotoView('wall')">状态墙</a>
      <a :class="{on:S.view==='logs'}" @click="gotoView('logs')">状态日志</a>
      <a :class="{on:S.view==='alerts'}" @click="gotoView('alerts')">告警记录</a>
      <a :class="{on:S.view==='report'}" @click="gotoView('report')">在线率报表</a>
      <a :class="{on:S.view==='system'}" @click="gotoView('system')">系统<i v-if="(S.host&&S.host.alerts&&S.host.alerts.length) || !S.monitor.monitor_enabled" class="navdot"></i></a>
      <a :class="{on:S.view==='settings'}" @click="gotoView('settings')">设置</a>
    </div>
    <div class="sp"></div>
    <div class="pills">
      <span class="pill" :class="{pop:S.pop.up}" title="正常" @click="pillClick('up')"><i class="dot d-up"></i><b>{{ totals.up }}</b></span>
      <span class="pill" :class="{pop:S.pop.down}" title="掉线" @click="pillClick('down')"><i class="dot d-down"></i><b>{{ totals.down }}</b></span>
      <span class="pill" :class="{pop:S.pop.paused}" title="暂停" @click="pillClick('paused')"><i class="dot d-paused"></i><b>{{ totals.paused }}</b></span>
    </div>
    <span class="bjclock" :title="'北京时间 ' + bjTime + '（按服务器时钟，浏览器与服务器相差 ' + (S.srvOff/1000).toFixed(1) + ' 秒）'">北京时间 <b>{{ bjTime.slice(11) }}</b></span>
    <span class="hostmini" v-if="S.host" @click="gotoView('system')" title="宿主机状态，点击查看详情">
      <span :class="'lv-'+lvl(S.host.cpu,S.hostTh.cpu)">CPU {{ Math.round(S.host.cpu) }}%</span>
      <span :class="'lv-'+lvl(S.host.mem,S.hostTh.mem)">内存 {{ Math.round(S.host.mem) }}%</span>
      <span :class="'lv-'+lvl(S.host.disk,S.hostTh.disk)">硬盘 {{ Math.round(S.host.disk) }}%</span>
      <span class="lv-ok">↓{{ fmtBps(S.host.rx) }}</span>
    </span>
    <span class="conn" :class="{off:!S.conn}" :title="S.lastPush ? '最近一次服务器推送：' + new Date(S.lastPush).toLocaleTimeString('zh-CN') : ''">{{ S.conn ? '● 实时' : '○ 重连中' }}<small v-if="S.conn && S.lastPush" class="pushago"> {{ pushAgo }}</small></span>
    <button class="iconbtn" :class="{offi:!S.popup}" :title="S.popup?'弹窗提醒：开（点击关闭）':'弹窗提醒：关（点击开启）'" @click="S.popup=!S.popup; toastInfo(S.popup?'弹窗提醒已开启':'弹窗提醒已关闭（掉线记录仍在「告警记录」里）')"><icon n="msg"></icon></button>
    <button class="iconbtn" :title="S.sound?'声音提醒：开':'声音提醒：关'" @click="S.sound=!S.sound; if(S.sound){enableAudio(); beep('up')}"><icon :n="S.sound ? 'bell' : 'belloff'"></icon></button>
    <span class="who" :title="isAdmin?'管理员':'只读账号：只能查看'">{{ S.me.user }}<i v-if="!isAdmin" class="ro">只读</i></span>
    <button class="iconbtn themebtn" @click="cycleTheme" :title="{auto:'主题：跟随系统',light:'主题：浅色',dark:'主题：深色'}[S.theme]+'（点击切换）'"><icon :n="{auto:'auto',light:'sun',dark:'moon'}[S.theme]"></icon></button>
    <button class="iconbtn" @click="logout" title="退出登录"><span class="deskonly">退出</span><span class="mobonly"><icon n="logout"></icon></span></button>
    <div class="healthbar" v-if="totals.total" :title="'在线 '+(totals.up/totals.total*100).toFixed(1)+'%'">
      <i :style="{width:(totals.up/totals.total*100)+'%',background:'var(--up)'}"></i>
      <i :style="{width:(totals.down/totals.total*100)+'%',background:'var(--down)'}"></i>
    </div>
  </div>
  <div class="banner off" v-if="!S.monitor.monitor_enabled">
    ⏸ 全局监控已关闭<template v-if="S.monitor.disabled_by">（{{ S.monitor.disabled_by }} 于 {{ fmtTime(S.monitor.disabled_at) }} 关闭）</template>：所有目标停止检测，不会告警，列表显示的是关闭前的最后状态。
    <button v-if="isAdmin" class="btn sm pri" @click="setMonitor(true)">开启监控</button>
  </div>
  <div class="banner" v-if="S.sound && S.notifPerm==='default'">
    浏览器切到后台时也想收到掉线提醒？<button class="btn sm" @click="askNotify">允许桌面通知</button>
  </div>

  <!-- MONITOR -->
  <div class="main" v-if="S.view==='monitor'">
    <div class="sidemask" v-if="S.sideOpen" @click="S.sideOpen=false"></div>
    <div class="side" :class="{open:S.sideOpen}">
      <div class="side-tools" v-if="isAdmin">
        <button class="btn sm" @click="newFolder">＋ 文件夹</button>
        <button class="btn sm" @click="editFolder()">属性</button>
        <button class="btn sm red" @click="deleteFolder" :disabled="!S.sel || S.sel===(F.root.value&&F.root.value.id)">删除</button>
      </div>
      <div class="tree"><tree-node v-if="F.root.value" :f="F.root.value" :depth="0"></tree-node></div>
    </div>
    <div class="content">
      <div class="toolbar">
        <span class="crumb">{{ folderPath(S.sel) }}</span>
        <button class="btn mobonly folderbtn" @click="S.sideOpen=true"><span class="ficw"><svg class="fic" viewBox="0 0 20 20"><path d="M2 5.5A1.5 1.5 0 0 1 3.5 4h4.1c.4 0 .8.16 1.06.44L10 5.8h6.5A1.5 1.5 0 0 1 18 7.3v7.2a1.5 1.5 0 0 1-1.5 1.5h-13A1.5 1.5 0 0 1 2 14.5z"/></svg></span>{{ folderPath(S.sel) }} ▾</button>
        <template v-if="isAdmin"><button class="btn pri" @click="newTest">＋ 新建<span class="deskonly">测试</span></button>
        <button class="btn deskonly" @click="openImport">导入</button></template>
        <button class="btn deskonly" @click="exportCSV">导出 CSV</button>
        <span class="batch" v-if="isAdmin"><span class="sep"></span>
        <span v-if="!checkedIds.length" class="muted">勾选监控点后可批量操作</span>
        <template v-else>
        <span class="muted">已选 <b>{{ checkedIds.length }}</b></span>
        <button class="btn" @click="doBatch('check')">立即检测</button>
        <button class="btn" @click="doBatch('pause')">暂停</button>
        <button class="btn" @click="doBatch('resume')">恢复</button>
        <button class="btn" @click="openMaint">维护</button>
        <button class="btn" @click="openMove">移动到…</button>
        <button class="btn" @click="setProject">设项目…</button>
        <button class="btn" @click="setBrand">设品牌型号…</button>
        <button class="btn" @click="openBatchSet">改设置</button>
        <button class="btn red" @click="doBatch('delete')">删除</button>
        <button class="btn" @click="S.checked = {}; S.lastChecked = null" title="取消全部勾选">取消选择</button>
        </template></span>
        <span class="sp"></span><span class="brk"></span>
        <input class="inp search" v-model="S.q" placeholder="搜索名称、地址、标签…" title="可搜：名称、地址、资产标签、所属项目、品牌型号、信息" style="width:190px">
        <select class="inp" v-model="S.statusFilter">
          <option value="">全部状态</option><option value="down">掉线</option><option value="up">正常</option><option value="paused">暂停</option>
        </select>
        <select class="inp deskonly" v-model="S.typeFilter"><option value="">全部类型</option><option value="icmp">ICMP</option><option value="tcp">TCP</option><option value="http">HTTP</option></select>
        <span class="colpick deskonly"><button class="btn" @click.stop="S.colMenu=!S.colMenu" title="选择表格里显示哪些列（也可以在列头上点右键）">显示列 ▾</button>
          <div class="colmenu" v-if="S.colMenu" @click.stop>
            <div class="hint" style="margin-bottom:4px">勾选要显示的列（状态、名称固定显示）</div>
            <label v-for="c in COLS" :key="c.k" class="colopt"><input type="checkbox" :checked="colOn(c.k)" @change="toggleCol(c.k)"> {{ c.n }}</label>
            <div style="margin-top:6px;display:flex;gap:6px"><button class="btn sm" @click="resetCols">恢复默认</button><button class="btn sm" @click="S.colMenu=false">完成</button></div>
          </div>
        </span>
        <label class="chk deskonly"><input type="checkbox" v-model="S.includeSub">含子文件夹</label>
      </div>
      <div class="tablewrap">
        <table class="grid" ref="gridTbl" :class="{fixed: hasColW}" :style="gridStyle">
          <thead><tr @contextmenu.prevent="S.colMenu=true">
            <th class="ns" style="width:28px"><input type="checkbox" :checked="allChecked" @change="toggleAll"></th>
            <th data-k="status" :style="thW('status')" @click="sortBy('status')">状态 <span class="ar" v-if="S.sortKey==='status'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'status')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th data-k="name" :style="thW('name')" @click="sortBy('name')">名称 <span class="ar" v-if="S.sortKey==='name'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'name')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th v-if="colOn('target')" data-k="target" :style="thW('target')" @click="sortBy('target')">目标 <span class="ar" v-if="S.sortKey==='target'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'target')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th v-if="colOn('type')" data-k="type" :style="thW('type')" @click="sortBy('type')">类型 <span class="ar" v-if="S.sortKey==='type'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'type')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th v-if="colOn('asset_tag')" data-k="asset_tag" :style="thW('asset_tag')" @click="sortBy('asset_tag')">资产标签 <span class="ar" v-if="S.sortKey==='asset_tag'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'asset_tag')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th v-if="colOn('project')" data-k="project" :style="thW('project')" @click="sortBy('project')">所属项目 <span class="ar" v-if="S.sortKey==='project'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'project')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th v-if="colOn('brand')" data-k="brand" :style="thW('brand')" @click="sortBy('brand')">品牌型号 <span class="ar" v-if="S.sortKey==='brand'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'brand')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th v-if="colOn('ms')" data-k="ms" :style="thW('ms')" @click="sortBy('ms')" style="text-align:right">回复 <span class="ar" v-if="S.sortKey==='ms'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'ms')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th v-if="colOn('uptime')" data-k="uptime" :style="thW('uptime')" @click="sortBy('uptime')" style="text-align:right">在线率(24h) <span class="ar" v-if="S.sortKey==='uptime'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'uptime')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th v-if="colOn('since')" data-k="since" :style="thW('since')" @click="sortBy('since')">最后变化 <span class="ar" v-if="S.sortKey==='since'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'since')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th v-if="S.includeSub && colOn('folder')" data-k="folder" :style="thW('folder')" @click="sortBy('folder')">文件夹 <span class="ar" v-if="S.sortKey==='folder'">{{ S.sortDir>0?'▲':'▼' }}</span><i class="rz" @mousedown.stop.prevent="startResize($event,'folder')" @click.stop @dblclick.stop="resetColW" title="拖动调整列宽，双击恢复默认"></i></th>
            <th v-if="colOn('msg')" class="ns">信息</th>
          </tr></thead>
          <tbody>
            <tr v-for="t in pageRows" :key="t.id" :class="['r-'+t.status, S.flash[t.id] ? 'flash-'+S.flash[t.id] : '', {sel: S.checked[t.id] || S.detailId===t.id}]" @click="openDetail(t.id)" @dblclick="editTest(t)">
              <td class="c-chk" @click.stop="toggleCheck(t,$event)"><input type="checkbox" :checked="!!S.checked[t.id]" style="pointer-events:none"></td>
 <td class="c-st"><span class="st" :class="'st-'+t.status"><i class="dot" :class="'d-'+t.status"></i>{{ ST_LABEL[t.status] }}<span v-if="t.fails && t.status!=='down'" class="hint">({{t.fails}})</span></span></td>
              <td class="c-name" :title="t.name">{{ t.name }}</td>
              <td v-if="colOn('target')" class="c-target" :title="t.target">{{ t.target }}</td>
              <td v-if="colOn('type')" class="c-type"><span class="tag" :class="t.type">{{ t.type }}</span></td>
              <td v-if="colOn('asset_tag')" class="asset c-asset" :title="t.asset_tag">{{ t.asset_tag || '' }}</td>
              <td v-if="colOn('project')" class="c-proj" :title="t.project">{{ t.project || '' }}</td>
              <td v-if="colOn('brand')" class="c-brand" :title="t.brand">{{ t.brand || '' }}</td>
              <td v-if="colOn('ms')" class="num c-ms">{{ msTxt(t.ms) }}</td>
              <td v-if="colOn('uptime')" class="num c-up">{{ upTxt(t.uptime) }}</td>
              <td v-if="colOn('since')" class="c-since" :title="fmtTime(t.since)">{{ ago(t.since) }}</td>
              <td v-if="S.includeSub && colOn('folder')" class="muted c-folder" :title="folderPath(t.folder_id)">{{ folderPath(t.folder_id) }}</td>
              <td v-if="colOn('msg')" class="muted c-msg" :title="t.msg">{{ t.msg }}</td>
            </tr>
          </tbody>
        </table>
        <div v-if="!pageRows.length" class="empty">
          <template v-if="!S.tests.length">还没有测试。点「＋ 新建测试」，或「导入」粘贴一批 IP / CSV。</template>
          <template v-else>没有符合条件的测试</template>
        </div>
      </div>
      <div class="pager">
        <span>共 {{ filtered.length }} 个</span>
        <template v-if="pageCount>1">
          <button class="btn sm" :disabled="S.page===0" @click="S.page--">上一页</button>
          <span>{{ S.page+1 }} / {{ pageCount }}</span>
          <button class="btn sm" :disabled="S.page>=pageCount-1" @click="S.page++">下一页</button>
        </template>
        <span class="sp"></span><span class="muted deskonly">提示：单击看详情，双击编辑；Shift 点复选框可连选</span>
      </div>
      <div class="detail" v-if="S.detailId && detailTest">
        <div class="detail-h">
          <span class="st" :class="'st-'+detailTest.status"><i class="dot" :class="'d-'+detailTest.status"></i>{{ ST_LABEL[detailTest.status] }}</span>
          <b>{{ detailTest.name }}</b><span class="muted">{{ detailTest.target }}</span><span class="tag" :class="detailTest.type">{{ detailTest.type }}</span>
          <span class="sp"></span>
          <template v-if="isAdmin"><button class="btn sm" @click="checkNow(detailTest.id)">立即检测</button>
          <button class="btn sm" @click="editTest(detailTest)">编辑</button></template>
          <button class="btn sm" @click="closeDetail">关闭 ✕</button>
        </div>
        <div class="detail-b2">
          <div class="dcol">
            <div class="upsec">
              <div class="uph"><b>近 {{ dayBars.n }} 天在线状态</b><span class="sp"></span><span v-if="dayBars.up!=null" :class="'upv '+(dayBars.up>=99.9?'ok':dayBars.up>=99?'mid':'bad')">{{ dayBars.up>=99.995?'100':dayBars.up.toFixed(2) }}% 在线</span><span v-else class="muted">{{ dayBars.loaded?'暂无数据':'加载中…' }}</span></div>
              <div class="ubars d90"><i v-for="x in dayBars.bars" :key="x.k" :class="['b-'+x.cls,{on:S.barTip&&S.barTip.k===x.k}]" @mouseenter="S.barTip=x" @click="S.barTip=x"></i></div>
              <div class="uaxis"><span>{{ dayBars.n }} 天前</span><span v-if="dayBars.downs">共掉线 {{ dayBars.downs }} 次</span><span>今天</span></div>
            </div>
            <div class="upsec">
              <div class="uph"><b>近 24 小时</b><span class="sp"></span><span v-if="hourBars.up!=null" :class="'upv '+(hourBars.up>=99.9?'ok':hourBars.up>=99?'mid':'bad')">{{ hourBars.up>=99.995?'100':hourBars.up.toFixed(2) }}% 在线</span></div>
              <div class="ubars h24"><i v-for="x in hourBars.bars" :key="x.k" :class="['b-'+x.cls,{on:S.barTip&&S.barTip.k===x.k}]" @mouseenter="S.barTip=x" @click="S.barTip=x"></i></div>
              <div class="uaxis"><span>24 小时前</span><span>现在</span></div>
            </div>
            <div class="utip" :class="S.barTip?'b-'+S.barTip.cls:''">
              <template v-if="S.barTip"><b>{{ S.barTip.label }}</b>　<template v-if="S.barTip.up==null">无数据</template><template v-else>在线 {{ S.barTip.up>=99.995?'100':S.barTip.up.toFixed(2) }}%<template v-if="S.barTip.downs">，掉线 {{ S.barTip.downs }} 次</template></template></template>
              <span v-else class="muted">点（或悬停）色块看当天/当小时详情</span>
            </div>
            <div class="h4" style="margin-top:10px">最近 {{ S.detail ? S.detail.samples.length : 0 }} 次回复时间（红线 = 失败）</div>
            <line-chart :points="samplePts" :slow="S.detail&&S.detail.eff.slow_ms" :h="80"></line-chart>
          </div>
          <div class="dcol">
            <div class="uph"><b>最近日志</b><span class="sp"></span><span class="muted" v-if="logRows.length">最近 {{ logRows.length }} 条</span></div>
            <div class="tline" v-if="S.detail">
              <div v-for="l in logRows" class="tl" :class="'tl-'+l.new">
                <i></i>
                <div class="tl-h"><b :class="'st-'+l.new">{{ ST_LABEL[l.new]||l.new }}</b><span class="muted">{{ l.cur ? '至今' : '持续' }} {{ durTxt(l.dur) }}</span><span class="sp"></span><span class="muted">{{ fmtTime(l.ts) }}</span></div>
                <div class="tl-m muted" v-if="l.msg">{{ l.msg }}</div>
              </div>
              <div v-if="!logRows.length" class="muted" style="padding:8px 0">暂无状态变化，一直{{ ST_LABEL[detailTest.status] }}</div>
            </div>
            <details class="dinfo">
              <summary>详细信息</summary>
              <div class="kv" v-if="S.detail">
              <span class="k">资产标签号</span><span>{{ detailTest.asset_tag || '—' }}</span>
              <span class="k">所属项目</span><span>{{ detailTest.project || '—' }}</span>
              <span class="k">品牌型号</span><span>{{ detailTest.brand || '—' }}</span>
              <span class="k">文件夹</span><span>{{ S.detail.path || '全部' }}</span>
              <span class="k">当前回复</span><span>{{ msTxt(detailTest.ms) }}</span>
              <span class="k">状态持续</span><span>{{ ago(detailTest.since).replace('前','') }}（自 {{ fmtTime(detailTest.since) }}）</span>
              <span class="k">最后检测</span><span>{{ fmtTime(detailTest.last_check) }}</span>
              <span class="k">信息</span><span>{{ detailTest.msg || '—' }}</span>
              <span class="k">检测间隔</span><span>{{ S.detail.eff.interval }} 秒，失败后 {{ S.detail.eff.retry }} 秒重试</span>
              <span class="k">掉线判定</span><span>连续 {{ S.detail.eff.fail_count }} 次失败</span>
              <span class="k">超时 / 参考线</span><span>{{ S.detail.eff.timeout }} / {{ S.detail.eff.slow_ms }} ms</span>
              <span class="k">告警</span><span>{{ [S.detail.eff.alert_down&&'掉线', S.detail.eff.alert_up&&'恢复'].filter(Boolean).join('、')||'关' }} → {{ [S.detail.eff.browser&&'浏览器', S.detail.eff.webhook&&'Webhook'].filter(Boolean).join('+')||'无' }}</span>
              </div>
            </details>
          </div>
        </div>
      </div>
    </div>
  </div>

  <!-- WALL -->
  <div class="wall" v-else-if="S.view==='wall'">
    <div class="wall-h">
      <b style="font-size:16px">状态墙</b>
      <span class="muted">按第</span>
      <select class="inp" v-model.number="S.wallDepth"><option v-for="d in maxDepth" :value="d">{{ d }}</option></select>
      <span class="muted">层文件夹分块（例如 第1层=楼，第2层=机房）</span>
      <span class="sp"></span>
      <span class="muted">共 {{ totals.total }} 个目标，掉线 <b style="color:var(--down)">{{ totals.down }}</b>，暂停 <b>{{ totals.paused }}</b></span>
      <button class="btn sm" @click="wallFull" title="全屏显示状态墙，适合挂大屏"><icon n="max" s="14"></icon> 大屏</button>
    </div>
    <div class="tiles">
      <div v-for="w in wallTiles" :key="w.f.id" class="tile" :class="{ 't-down blink': w.c.down>0, 't-none': !w.c.down && !w.c.up }" @click="wallClick(w.f.id)">
        <div class="tt" :title="w.path"><span class="pct">{{ w.c.total ? Math.floor(w.c.up/w.c.total*1000)/10 : 0 }}%</span>{{ w.path }}</div>
        <div class="big">
          <span><b style="color:var(--up)">{{ w.c.up }}</b> <span class="muted">正常</span></span>
          <span v-if="w.c.down"><b style="color:var(--down)">{{ w.c.down }}</b> <span class="muted">掉线</span></span>
          <span v-if="w.c.paused"><b style="color:var(--pause)">{{ w.c.paused }}</b> <span class="muted">暂停</span></span>
        </div>
        <div class="bar">
          <i :style="{width:(w.c.up/w.c.total*100)+'%',background:'var(--up)'}"></i>
          <i :style="{width:(w.c.down/w.c.total*100)+'%',background:'var(--down)'}"></i>
          <i :style="{width:(w.c.paused/w.c.total*100)+'%',background:'var(--unk)'}"></i>
        </div>
        <div class="muted" style="font-size:12px;margin-top:4px">共 {{ w.c.total }}</div>
        <div class="downs" v-if="w.c.down">{{ w.c.downs.join('、') }}</div>
      </div>
    </div>
    <div v-if="!wallTiles.length" class="empty">还没有文件夹。先在「监控」里按楼/机房建文件夹并放入测试。</div>
  </div>

  <!-- LOGS -->
  <div class="page" v-else-if="S.view==='logs'">
    <div class="card">
      <div class="filters">
        <select class="inp" v-model="S.logs.folder"><option value="">全部文件夹</option><option v-for="o in folderOptions" :value="o.id">{{ o.label }}</option></select>
        <select class="inp" v-model="S.logs.status"><option value="">全部变化</option><option value="down">变为掉线</option><option value="up">变为正常</option><option value="paused">暂停</option></select>
        <input class="inp" v-model="S.logs.q" placeholder="名称 / 地址 / 信息" @keyup.enter="S.logs.page=0;loadLogs()">
        <span class="muted">从</span><input class="inp" type="datetime-local" v-model="S.logs.from">
        <span class="muted">到</span><input class="inp" type="datetime-local" v-model="S.logs.to">
        <button class="btn pri" @click="S.logs.page=0;loadLogs()">查询</button>
        <span class="muted">默认最近 7 天 · 共 {{ S.logs.total }} 条</span>
      </div>
      <table class="grid">
        <thead><tr><th class="ns">时间</th><th class="ns">名称</th><th class="ns">目标</th><th class="ns">文件夹</th><th class="ns">变化</th><th class="ns">回复</th><th class="ns">信息</th></tr></thead>
        <tbody><tr v-for="l in S.logs.rows" :key="l.id">
          <td>{{ fmtTime(l.ts) }}</td><td>{{ l.test_name }}</td><td>{{ l.target }}</td><td class="muted">{{ l.folder }}</td>
          <td><span :class="'st-'+l.old">{{ ST_LABEL[l.old]||l.old }}</span> → <b :class="'st-'+l.new">{{ ST_LABEL[l.new]||l.new }}</b></td>
          <td class="num">{{ msTxt(l.ms) }}</td><td class="muted" :title="l.msg">{{ l.msg }}</td>
        </tr></tbody>
      </table>
      <div v-if="!S.logs.rows.length" class="empty">{{ S.logs.loading ? '加载中…' : '没有记录' }}</div>
      <div class="pager" v-if="S.logs.total>200">
        <button class="btn sm" :disabled="S.logs.page===0" @click="S.logs.page--;loadLogs()">上一页</button>
        <span>{{ S.logs.page+1 }} / {{ Math.ceil(S.logs.total/200) }}</span>
        <button class="btn sm" :disabled="(S.logs.page+1)*200>=S.logs.total" @click="S.logs.page++;loadLogs()">下一页</button>
      </div>
    </div>
  </div>

  <!-- ALERTS -->
  <div class="page" v-else-if="S.view==='alerts'">
    <div class="card">
      <div class="filters">
        <input class="inp" v-model="S.alerts.q" placeholder="搜索告警内容" @keyup.enter="S.alerts.page=0;loadAlerts()">
        <button class="btn pri" @click="S.alerts.page=0;loadAlerts()">查询</button>
        <span class="muted">共 {{ S.alerts.total }} 条 · 同一文件夹一轮内达到阈值的掉线会合并成一条「大面积掉线」</span>
      </div>
      <table class="grid">
        <thead><tr><th class="ns">时间</th><th class="ns">类型</th><th class="ns">标题</th><th class="ns">数量</th><th class="ns">发送到</th><th class="ns">发送错误</th></tr></thead>
        <tbody><tr v-for="a in S.alerts.rows" :key="a.id" :title="a.body">
          <td>{{ fmtTime(a.ts) }}</td>
          <td><span class="badge" :class="'b-'+a.kind">{{ {down:'掉线',up:'恢复',mass_down:'合并掉线',mass_up:'合并恢复',summary:'限速汇总'}[a.kind]||a.kind }}</span></td>
          <td style="max-width:520px">{{ a.title }}</td><td class="num">{{ a.count }}</td><td class="muted">{{ a.delivery }}</td><td class="err">{{ a.err }}</td>
        </tr></tbody>
      </table>
      <div v-if="!S.alerts.rows.length" class="empty">还没有告警</div>
      <div class="pager" v-if="S.alerts.total>200">
        <button class="btn sm" :disabled="S.alerts.page===0" @click="S.alerts.page--;loadAlerts()">上一页</button>
        <span>{{ S.alerts.page+1 }} / {{ Math.ceil(S.alerts.total/200) }}</span>
        <button class="btn sm" :disabled="(S.alerts.page+1)*200>=S.alerts.total" @click="S.alerts.page++;loadAlerts()">下一页</button>
      </div>
    </div>
  </div>

  <!-- REPORT -->
  <div class="page" v-else-if="S.view==='report'">
    <div class="card">
      <div class="filters">
        <select class="inp" v-model="S.report.folder"><option value="">全部文件夹</option><option v-for="o in folderOptions" :value="o.id">{{ o.label }}</option></select>
        <select class="inp" v-model="S.report.range"><option value="1h">最近 1 小时</option><option value="24h">最近 24 小时</option><option value="7d">最近 7 天</option><option value="30d">最近 30 天</option><option value="custom">自定义</option></select>
        <template v-if="S.report.range==='custom'"><input class="inp" type="datetime-local" v-model="S.report.from"><span class="muted">到</span><input class="inp" type="datetime-local" v-model="S.report.to"></template>
        <button class="btn pri" @click="loadReport">生成</button>
        <button class="btn" @click="exportReport" :disabled="!S.report.rows.length">导出 CSV</button>
        <span class="muted" v-if="reportSummary">{{ reportSummary.n }} 个目标 · 平均在线率 {{ upTxt(reportSummary.avg) }} · 100% 的 {{ reportSummary.full }} 个 · 掉线共 {{ reportSummary.outages }} 次</span>
      </div>
      <table class="grid">
        <thead><tr>
          <th @click="reportSort('name')">名称</th><th @click="reportSort('target')">目标</th><th @click="reportSort('folder')">文件夹</th>
          <th @click="reportSort('uptime')" style="text-align:right">在线率 <span class="ar" v-if="S.report.sortKey==='uptime'">{{ S.report.sortDir>0?'▲':'▼' }}</span></th>
          <th @click="reportSort('outages')" style="text-align:right">掉线次数</th><th @click="reportSort('down_secs')" style="text-align:right">掉线时长</th>
          <th @click="reportSort('avg_ms')" style="text-align:right">平均回复</th><th @click="reportSort('max_ms')" style="text-align:right">最大回复</th><th @click="reportSort('checks')" style="text-align:right">检测次数</th><th @click="reportSort('status')">当前</th>
        </tr></thead>
        <tbody><tr v-for="r in reportRows" :key="r.id">
          <td>{{ r.name }}</td><td>{{ r.target }}</td><td class="muted">{{ r.folder }}</td>
          <td class="num" :style="{color: r.uptime>=0 && r.uptime<99 ? 'var(--down)' : ''}">{{ upTxt(r.uptime) }}</td>
          <td class="num">{{ r.outages }}</td><td class="num">{{ r.down_secs ? dur(r.down_secs) : '—' }}</td>
          <td class="num">{{ r.uptime > 0 ? r.avg_ms.toFixed(1)+' ms' : '—' }}</td><td class="num">{{ r.uptime > 0 ? r.max_ms+' ms' : '—' }}</td><td class="num">{{ r.checks }}</td>
          <td><span class="st" :class="'st-'+r.status"><i class="dot" :class="'d-'+r.status"></i>{{ ST_LABEL[r.status] }}</span></td>
        </tr></tbody>
      </table>
      <div v-if="!S.report.rows.length" class="empty">{{ S.report.loading ? '计算中…' : '没有数据' }}</div>
    </div>
  </div>

  <!-- SETTINGS -->
  <div class="page" v-else-if="S.view==='system'">
    <div class="card monitor-card" :class="{off:!S.monitor.monitor_enabled}">
      <div class="mc-row">
        <div>
          <h3 style="margin:0">全局监控</h3>
          <div class="hint" v-if="S.monitor.monitor_enabled">正在监控全部 {{ totals.total }} 个目标（单个暂停的除外）。关闭后所有检测和告警立即停止，适合整体停电、搬机房、网络割接时用。</div>
          <div class="hint" v-else>已关闭<template v-if="S.monitor.disabled_by">：{{ S.monitor.disabled_by }} 于 {{ fmtTime(S.monitor.disabled_at) }}</template>。不检测、不告警，开启后马上重新检测全部目标。</div>
        </div>
        <span class="sp"></span>
        <label class="switch" :class="{dis:!isAdmin}" :title="isAdmin?'':'只读账号不能操作'"><input type="checkbox" :checked="S.monitor.monitor_enabled" :disabled="!isAdmin" @change="setMonitor($event.target.checked); $event.target.checked=S.monitor.monitor_enabled"><i></i><b>{{ S.monitor.monitor_enabled ? '监控中' : '已关闭' }}</b></label>
      </div>
    </div>

    <div class="card" v-if="S.host">
      <h3>宿主机状态 <span class="muted" style="font-weight:400;font-size:12px"><template v-if="S.me.version">PingMon v{{ S.me.version }}<template v-if="S.me.build">（构建 {{ S.me.build }}）</template> · </template>{{ S.host.hostname }} · {{ S.host.cores }} 核 · 已运行 {{ dur(S.host.uptime) }} · 每 5 秒刷新</span></h3>
      <div class="gauges">
        <div class="gauge" :class="'lv-'+lvl(S.host.cpu,S.hostTh.cpu)"><div class="gk">CPU</div><div class="gv">{{ S.host.cpu.toFixed(1) }}<small>%</small></div><div class="gb"><i :style="{width:S.host.cpu+'%'}"></i></div><div class="gs">负载 {{ S.host.load1 }} / {{ S.host.load5 }} / {{ S.host.load15 }}</div></div>
        <div class="gauge" :class="'lv-'+lvl(S.host.mem,S.hostTh.mem)"><div class="gk">内存</div><div class="gv">{{ S.host.mem.toFixed(1) }}<small>%</small></div><div class="gb"><i :style="{width:S.host.mem+'%'}"></i></div><div class="gs">{{ fmtBytes(S.host.mem_used) }} / {{ fmtBytes(S.host.mem_total) }}<template v-if="S.host.swap_total"> · 交换 {{ fmtBytes(S.host.swap_used) }}</template></div></div>
        <div class="gauge" :class="'lv-'+lvl(S.host.disk,S.hostTh.disk)"><div class="gk">硬盘（数据盘）</div><div class="gv">{{ S.host.disk.toFixed(1) }}<small>%</small></div><div class="gb"><i :style="{width:S.host.disk+'%'}"></i></div><div class="gs">{{ fmtBytes(S.host.disk_used) }} / {{ fmtBytes(S.host.disk_total) }}，剩 {{ fmtBytes(S.host.disk_total-S.host.disk_used) }}</div></div>
        <div class="gauge lv-ok"><div class="gk">带宽</div><div class="gv net"><span style="color:#2fbf62">↓ {{ fmtBps(S.host.rx) }}</span><span style="color:#f59e0b">↑ {{ fmtBps(S.host.tx) }}</span></div><div class="gs">本程序内存 {{ fmtBytes(S.host.app_rss) }} · 数据库 {{ fmtBytes(S.host.db_bytes) }}</div></div>
      </div>
      <div class="charts2">
        <div><div class="h4">最近 1 小时 CPU <span style="color:#4c8dff">■</span> 内存 <span style="color:#a855f7">■</span>（%）</div><spark-chart :series="hostSeries.cpu" :max="100" unit="%"></spark-chart></div>
        <div><div class="h4">最近 1 小时 带宽 下行 <span style="color:#2fbf62">■</span> 上行 <span style="color:#f59e0b">■</span></div><spark-chart :series="hostSeries.net" :fmt="fmtBps"></spark-chart></div>
      </div>
      <div class="form" style="margin-top:12px" v-if="isAdmin && S.sysForm">
        <label class="l" style="align-self:start;margin-top:6px">告警阈值</label>
        <span>CPU <input class="inp" type="number" style="width:64px" v-model="S.sysForm.host_cpu">%　内存 <input class="inp" type="number" style="width:64px" v-model="S.sysForm.host_mem">%　硬盘 <input class="inp" type="number" style="width:64px" v-model="S.sysForm.host_disk">%　<button class="btn sm pri" style="margin-left:6px" @click="saveSys">保存</button>
        <div class="hint" style="margin-top:4px">CPU/内存持续 1 分钟超过才报，硬盘超过立即报；同一项 30 分钟内只报一次，走浏览器提醒和 Webhook。</div></span>
      </div>
    </div>

    <div class="card" v-if="S.storage">
      <h3>存储占用 <button class="btn sm" style="margin-left:8px" @click="loadStorage">刷新</button></h3>
      <div class="stats" style="margin-bottom:12px">
        <div class="stat"><div class="v">{{ fmtBytes(S.storage.db_bytes) }}</div><div class="k">数据库总大小</div></div>
        <div class="stat"><div class="v">{{ fmtBytes(S.storage.per_day_bytes) }}</div><div class="k">每天新增约</div></div>
        <div class="stat"><div class="v">{{ fmtBytes(S.storage.steady_bytes) }}</div><div class="k">按当前保留设置，稳定后约占</div></div>
        <div class="stat"><div class="v">{{ fmtBytes(S.storage.disk_free) }}</div><div class="k">硬盘剩余（共 {{ fmtBytes(S.storage.disk_total) }}）</div></div>
      </div>
      <table class="ugrid">
        <thead><tr><th>数据</th><th style="text-align:right">条数</th><th style="text-align:right">占用</th><th style="text-align:right">近 24 小时新增</th><th>最早一条</th><th>保留</th></tr></thead>
        <tbody><tr v-for="t in S.storage.tables" :key="t.name">
          <td>{{ t.label }}</td><td class="num" style="text-align:right">{{ fmtNum(t.rows) }}</td><td style="text-align:right">{{ fmtBytes(t.bytes) }}</td>
          <td style="text-align:right">{{ t.per_24h ? fmtNum(t.per_24h) : '—' }}</td><td>{{ t.oldest ? fmtTime(t.oldest) : '—' }}</td>
          <td><template v-if="t.keep_key && isAdmin && S.sysForm"><input class="inp" type="number" min="1" style="width:70px" v-model="S.sysForm[t.keep_key]"> 天</template><template v-else-if="t.keep_days">{{ t.keep_days }} 天</template><template v-else>长期</template></td>
        </tr></tbody>
      </table>
      <div class="hint" style="margin:8px 0">数据量最大的是「5 分钟明细统计」：每个目标每 5 分钟一条（2000 个目标一天约 57 万条）。超过保留天数的明细会自动合并成「1 小时汇总」（体积约为 1/12），报表照常可查；状态日志和告警记录到期自动删除。系统每小时自动整理一次。</div>
      <div v-if="isAdmin" style="display:flex;gap:8px;align-items:center;flex-wrap:wrap">
        <button class="btn pri" @click="saveSys">保存保留设置</button>
        <button class="btn" :disabled="!!S.cleaning" @click="runCleanup(false)">{{ S.cleaning==='quick' ? '清理中…' : '立即清理' }}</button>
        <button class="btn" :disabled="!!S.cleaning" @click="runCleanup(true)">{{ S.cleaning==='full' ? '压缩中…' : '深度压缩（释放硬盘空间）' }}</button>
        <span class="hint" v-if="S.cleanRes">完成，用时 {{ S.cleanRes.seconds.toFixed(1) }} 秒：合并明细 {{ fmtNum(S.cleanRes.rolled_up) }} 条，删除过期日志 {{ fmtNum(S.cleanRes.del_log) }}、汇总 {{ fmtNum(S.cleanRes.del_hourly) }}、告警 {{ fmtNum(S.cleanRes.del_alerts) }}、已删目标残留 {{ fmtNum(S.cleanRes.del_orphans) }} 条，释放 {{ fmtBytes(Math.max(0,S.cleanRes.freed_bytes)) }}</span>
      </div>
    </div>
    <div class="card ntp-card">
      <h3>时间同步（NTP） <span class="hint">服务器当前北京时间 {{ bjTime }}</span></h3>
      <div class="ntp-grid">
        <div>
          <label class="l">NTP 服务器（一行一个，最多 8 个）</label>
          <textarea class="inp" rows="4" v-model="S.ntpForm.servers" :disabled="!isAdmin" style="width:100%;font-family:ui-monospace,Menlo,monospace"></textarea>
          <label class="chk" style="margin-top:6px"><input type="checkbox" v-model="S.ntpForm.apply_host" :disabled="!isAdmin || !(S.ntp&&S.ntp.host_mounted)"> 同时设为宿主机的对时服务器（写入 systemd-timesyncd，自动生效）</label>
          <div class="hint" v-if="S.ntp">{{ S.ntp.host_mounted ? (S.ntp.applied || '') : '宿主机目录未挂载，只做检测' }}</div>
          <div style="margin-top:8px"><button class="btn pri" v-if="isAdmin" @click="saveNtp" :disabled="!!S.ntpBusy">保存</button> <button class="btn" @click="checkNtp" :disabled="!!S.ntpBusy">立即检测</button> <span class="hint">{{ S.ntpBusy }}</span></div>
        </div>
        <div>
          <table class="grid sm">
            <thead><tr><th class="ns">服务器</th><th class="ns">状态</th><th class="ns" style="text-align:right">时间偏差</th><th class="ns" style="text-align:right">往返延迟</th></tr></thead>
            <tbody><tr v-for="r in (S.ntp&&S.ntp.results)||[]" :key="r.server">
              <td>{{ r.server }}</td>
              <td><span :class="'ntp-'+ntpLevel(r)">{{ !r.ok ? '失败' : ntpLevel(r)==='ok' ? '正常' : ntpLevel(r)==='warn' ? '偏差较大' : '时间不准' }}</span></td>
              <td class="num">{{ r.ok ? (r.offset_ms>0?'+':'') + r.offset_ms.toFixed(1) + ' ms' : '' }}</td>
              <td class="num" :title="r.err">{{ r.ok ? r.rtt_ms.toFixed(1) + ' ms' : r.err }}</td>
            </tr></tbody>
          </table>
          <div class="hint" style="margin-top:6px" v-if="S.ntp&&S.ntp.last_check">每 10 分钟自动检测一次，上次 {{ fmtTime(S.ntp.last_check) }}。偏差 = NTP 时间 − 本服务器时间，小于 100 ms 为正常。</div>
        </div>
      </div>
    </div>
  </div>

  <div class="page" v-else-if="S.view==='settings'">
    <div class="card"><h3>本机提醒 <span class="hint">（只对这台设备/浏览器生效）</span></h3>
      <div class="swrow"><label class="switch"><input type="checkbox" v-model="S.popup"><i></i></label><div><b>弹窗提醒</b><div class="hint">掉线/恢复时在页面右上角弹出提示。关掉后不弹，但告警记录、红色计数照常。</div></div></div>
      <div class="swrow"><label class="switch"><input type="checkbox" v-model="S.sound"><i></i></label><div><b>声音提醒</b><div class="hint">掉线时响铃（同顶栏的铃铛按钮）。</div></div></div>
    </div>
    <div class="card" v-if="!isAdmin"><h3>只读账号</h3><div class="hint">你可以查看监控、状态墙、日志和报表，并接收网页声音/弹窗提醒；修改测试和设置需要管理员账号。</div></div>
    <div class="card" v-if="isAdmin && S.cfg">
      <h3>告警通道（通用 Webhook）</h3>
      <div class="form">
        <label class="l">Webhook 地址</label><input class="inp" v-model="S.cfg.webhook_url" placeholder="留空 = 只在网页弹窗和告警记录里显示">
        <label class="l">消息格式</label>
        <select class="inp" v-model="S.cfg.webhook_format" style="width:260px">
          <option value="generic">通用 JSON（title/text/kind/folder/count/time）</option>
          <option value="wecom">企业微信群机器人</option><option value="dingtalk">钉钉群机器人（关键字方式）</option><option value="feishu">飞书群机器人</option>
        </select>
        <label class="l">外联代理</label><span><input class="inp" v-model.trim="S.cfg.webhook_proxy" placeholder="留空 = 直连" style="width:320px"> <span class="hint">内网没有外网时填外联网关，如 <code>http://10.1.1.100:3128</code>；只有发告警走它，监控探测不受影响。填好点「发送测试消息」验证。</span></span>
        <label class="l">标题前缀</label><input class="inp" v-model="S.cfg.title_prefix" style="width:200px">
        <label class="l">合并等待窗口</label><span><input class="inp" type="number" v-model.number="S.cfg.alert_window" style="width:80px"> 秒 <span class="hint">同一文件夹的掉线先攒这么久，达到文件夹的「合并告警阈值」就合并成一条</span></span>
        <label class="l">大面积掉线冷却</label><span><input class="inp" type="number" v-model.number="S.cfg.mass_cooldown" style="width:80px"> 秒 <span class="hint">发出合并告警后这段时间内，该文件夹新增掉线继续合并发送</span></span>
        <label class="l">Webhook 限速</label><span><input class="inp" type="number" v-model.number="S.cfg.rate_per_min" style="width:80px"> 条/分钟 <span class="hint">超出的并入一条汇总稍后发送</span></span>
        <label class="l">断网判断基准</label><span>
          <span v-for="(x, i) in S.cfg.self_anchors" :key="i" style="display:inline-block;margin:0 12px 6px 0"><input class="inp" v-model.trim="S.cfg.self_anchors[i]" :placeholder="'IPv4 地址 ' + (i + 1)" style="width:150px"> <span class="hint" :style="{ color: (S.anchorRes[x] || {}).ok === false ? '#d03b3b' : '' }">{{ anchorTxt(x) }}</span></span>
          <button class="btn" @click="testAnchors" :disabled="S.anchorBusy || !S.cfg.self_anchors.some(x => x)">{{ S.anchorBusy ? '检测中…' : '检测' }}</button>
          <div class="hint">填监控机应该一直能 ping 通的地址，最多 4 个，比如内网网关、核心交换机或公共 DNS。大量目标同时掉线时，如果这几个也全部不通，就判定为监控机自身断网：只发一条「监控机网络异常」，不再逐个告警，恢复后发一条恢复通知。全部留空 = 关闭这个功能。改完点下面的「保存」生效。</div>
        </span>
        <span></span><span><button class="btn pri" @click="saveCfg">保存</button> <button class="btn" @click="testHook" :disabled="!S.cfg.webhook_url">发送测试消息</button> <span class="hint">{{ S.cfgMsg }}</span></span>
      </div>
    </div>
    <div class="card" v-if="isAdmin">
      <h3>检测默认设置（全局）</h3>
      <div class="hint" style="margin-bottom:8px">所有监控点默认用这里的值。单个监控点或文件夹里对应项留空就跟着这里走；填了数字就用自己的，清空即改回默认。</div>
      <settings-editor v-if="S.gdef" :model="S.gdef" :parent-eff="null" :is-root="true"></settings-editor>
      <div style="margin-top:10px"><button class="btn pri" @click="saveGlobalDefaults">保存默认设置</button> <span class="hint">{{ S.gdefMsg }}</span></div>
    </div>
    <div class="card">
      <h3>浏览器提醒</h3>
      <div class="form">
        <label class="l">声音</label><span><label class="chk"><input type="checkbox" v-model="S.sound"> 掉线/恢复时播放提示音</label> <button class="btn sm" @click="enableAudio();beep('mass_down')">试听掉线声</button></span>
        <label class="l">桌面通知</label><span>{{ {granted:'已允许',denied:'已被浏览器拒绝（需在浏览器网站设置里改）',default:'未设置',unsupported:'当前浏览器不支持'}[S.notifPerm] }} <button v-if="S.notifPerm==='default'" class="btn sm" @click="askNotify">允许</button></span>
      </div>
    </div>
    <div class="card">
      <h3>修改我的密码（{{ S.me.user }}）</h3>
      <div class="form" style="max-width:460px">
        <label class="l">原密码</label><input class="inp" type="password" v-model="S.pw.old" autocomplete="current-password">
        <label class="l">新密码</label><input class="inp" type="password" v-model="S.pw.new1" autocomplete="new-password">
        <label class="l">再输一次</label><input class="inp" type="password" v-model="S.pw.new2" autocomplete="new-password">
        <span></span><span><button class="btn pri" @click="changePw">修改</button> <span class="hint">{{ S.pw.msg }}</span></span>
      </div>
    </div>
    <div class="card" v-if="isAdmin">
      <h3>配置备份与恢复 <span class="hint">包含监控点、文件夹及其设置、检测默认值、告警通道、保留期、NTP、账号；不含历史日志和统计</span></h3>
      <div class="bk-actions">
        <button class="btn pri" @click="exportBackup">⬇ 一键导出备份</button>
        <label class="btn">⬆ 从文件恢复…<input type="file" accept=".json,application/json" style="display:none" @change="restoreUpload"></label>
        <button class="btn" @click="saveBackupNow" :disabled="!!S.bkBusy">在服务器上存一份</button>
        <span class="hint">{{ S.bkBusy }}</span>
      </div>
      <div class="hint" style="margin:8px 0 6px">服务器每天 03:00 自动备份一次，保留最近 14 份；每次恢复前也会自动先存一份当前配置。</div>
      <table class="grid sm" v-if="S.backups.length">
        <thead><tr><th class="ns">时间</th><th class="ns">类型</th><th class="ns" style="text-align:right">大小</th><th class="ns"></th></tr></thead>
        <tbody><tr v-for="b in S.backups.slice(0,20)" :key="b.name">
          <td>{{ fmtTime(b.time) }}</td><td>{{ b.kind }}</td><td class="num">{{ fmtSize(b.size) }}</td>
          <td style="text-align:right"><a class="btn sm" :href="'/api/backups/'+encodeURIComponent(b.name)">下载</a> <button class="btn sm" @click="restoreStored(b.name)" :disabled="!!S.bkBusy">恢复到此</button></td>
        </tr></tbody>
      </table>
      <div class="hint" v-else>服务器上还没有备份。</div>
    </div>
    <div class="card" v-if="isAdmin">
      <h3>账号管理</h3>
      <table class="grid ugrid">
        <thead><tr><th>用户名</th><th>角色</th><th>备注</th><th>创建时间</th><th></th></tr></thead>
        <tbody><tr v-for="u in S.users" :key="u.id">
          <td><b>{{ u.username }}</b><span class="muted" v-if="u.username===S.me.user">（我）</span></td>
          <td><select class="inp sm" :value="u.role" @change="setUserRole(u, $event.target.value)"><option value="admin">管理员</option><option value="viewer">只读</option></select></td>
          <td class="muted">{{ u.note }}</td><td class="muted">{{ fmtTime(u.created) }}</td>
          <td style="text-align:right"><button class="btn sm" @click="resetUserPw(u)">改密码</button> <button class="btn sm red" @click="delUser(u)" :disabled="u.username===S.me.user">删除</button></td>
        </tr></tbody>
      </table>
      <div class="form" style="max-width:560px;margin-top:12px">
        <label class="l">新用户名</label><input class="inp" v-model="S.uform.username" placeholder="例如 zhiban1" autocomplete="off">
        <label class="l">密码</label><span><input class="inp" v-model="S.uform.password" placeholder="至少 8 位" autocomplete="new-password" style="width:200px"> <button class="btn sm" @click="genPw">随机生成</button></span>
        <label class="l">角色</label><select class="inp" v-model="S.uform.role" style="width:200px"><option value="viewer">只读（只能看，不能改）</option><option value="admin">管理员（全部权限）</option></select>
        <label class="l">备注</label><input class="inp" v-model="S.uform.note" placeholder="例如 值班室大屏">
        <span></span><span><button class="btn pri" @click="addUser">添加账号</button> <span class="hint">{{ S.uform.msg }}</span></span>
      </div>
      <div class="hint">改角色或改密码后，该账号需要重新登录。至少保留一个管理员。</div>
    </div>
    <div class="card" v-if="S.stats">
      <h3>引擎状态 <button class="btn sm" @click="loadStats">刷新</button></h3>
      <div class="stats">
        <div class="stat"><div class="v">{{ S.stats.tests }}</div><div class="k">测试数</div></div>
        <div class="stat"><div class="v">{{ S.stats.checks_per_sec.toFixed(1) }}</div><div class="k">每秒检测</div></div>
        <div class="stat"><div class="v">{{ S.stats.icmp_sent }}</div><div class="k">ICMP 已发</div></div>
        <div class="stat"><div class="v">{{ S.stats.icmp_recv }}</div><div class="k">ICMP 收到</div></div>
        <div class="stat"><div class="v">{{ S.stats.icmp_pending }}</div><div class="k">ICMP 等待中</div></div>
        <div class="stat"><div class="v">{{ S.stats.tcp_inflight }} / {{ S.stats.http_inflight }}</div><div class="k">TCP / HTTP 进行中</div></div>
        <div class="stat"><div class="v">{{ S.stats.mem_mb }} MB</div><div class="k">内存</div></div>
        <div class="stat"><div class="v">{{ S.stats.sse_clients }}</div><div class="k">在线页面</div></div>
        <div class="stat"><div class="v" style="font-size:13px">{{ fmtTime(S.stats.started_at) }}</div><div class="k">启动时间</div></div>
      </div>
      <div class="err" v-if="S.stats.icmp_error">{{ S.stats.icmp_error }}</div>
    </div>
  </div>

  <!-- DIALOGS -->
  <div class="mask" v-if="S.dlg" @mousedown.self="S.dlg=null">
    <div class="dlg" v-if="S.dlg.type==='folder'">
      <div class="dlg-h">{{ S.dlg.isNew ? '新建文件夹' : (S.dlg.isRoot ? '全局默认值（根文件夹）' : '文件夹属性') }}</div>
      <div class="dlg-b">
        <div class="form">
          <label class="l">名称</label><input class="inp" v-model="S.dlg.f.name" placeholder="例如：A 楼 / 3F 机房">
          <template v-if="!S.dlg.isRoot"><label class="l">上级文件夹</label><select class="inp" v-model="S.dlg.f.parent_id"><option v-for="o in folderMoveOptions" :value="o.id">{{ o.label }}</option></select></template>
          <label class="l">排序号</label><input class="inp" type="number" v-model.number="S.dlg.f.sort" style="width:90px">
          <label class="l">暂停监控</label><label class="chk"><input type="checkbox" v-model="S.dlg.f.paused"> 暂停此文件夹下所有测试</label>
          <label class="l">维护到</label><span><input class="inp" type="datetime-local" v-model="S.dlg.f.maint_until"> <button class="btn sm" @click="S.dlg.f.maint_until=''">清除</button> <span class="hint">期间不检测不告警</span></span>
        </div>
        <settings-editor :model="S.dlg.f.settings" :parent-eff="S.dlg.isRoot ? null : parentEffForFolder" :is-root="S.dlg.isRoot"></settings-editor>
        <div class="err">{{ S.dlg.err }}</div>
      </div>
      <div class="dlg-f"><button class="btn" @click="S.dlg=null">取消</button><button class="btn pri" @click="saveFolder">保存</button></div>
    </div>

    <div class="dlg" v-if="S.dlg.type==='test'">
      <div class="dlg-h">{{ S.dlg.isNew ? '新建测试' : '编辑测试' }}</div>
      <div class="dlg-b">
        <div class="form">
          <label class="l">文件夹</label><select class="inp" v-model="S.dlg.t.folder_id"><option v-for="o in folderOptions" :value="o.id">{{ o.label }}</option></select>
          <label class="l">类型</label>
          <span><label class="chk"><input type="radio" value="icmp" v-model="S.dlg.t.type"> ICMP Ping</label>　<label class="chk"><input type="radio" value="tcp" v-model="S.dlg.t.type"> TCP 端口</label>　<label class="chk"><input type="radio" value="http" v-model="S.dlg.t.type"> HTTP/HTTPS</label></span>
          <label class="l">目标</label><input class="inp" v-model="S.dlg.t.target" :placeholder="{icmp:'IP 或主机名，如 10.1.2.3',tcp:'主机:端口，如 10.1.2.3:22',http:'网址，如 https://example.com/health'}[S.dlg.t.type]">
          <label class="l">名称</label><input class="inp" v-model="S.dlg.t.name" placeholder="留空则用目标地址">
          <label class="l">资产标签号</label><input class="inp" v-model="S.dlg.t.asset_tag" placeholder="可选，如 ZC-2024-0001">
          <label class="l">所属项目</label><input class="inp" v-model="S.dlg.t.project" list="projlist" placeholder="可选，如 智慧园区一期"><datalist id="projlist"><option v-for="p in projectList" :key="p" :value="p"></option></datalist>
          <label class="l">品牌型号</label><input class="inp" v-model="S.dlg.t.brand" list="brandlist" placeholder="可选，如 华为 S5735-L48T4S"><datalist id="brandlist"><option v-for="p in brandList" :key="p" :value="p"></option></datalist>
          <template v-if="S.dlg.t.type==='http'">
            <label class="l">期望状态码</label><input class="inp" v-model="S.dlg.t.opts.expect" placeholder="默认 200-399，可写 200 或 200,301">
            <label class="l">页面关键字</label><input class="inp" v-model="S.dlg.t.opts.keyword" placeholder="可选：返回内容必须包含">
            <label class="l">证书</label><label class="chk"><input type="checkbox" v-model="S.dlg.t.opts.ignore_tls"> 忽略证书错误（内网自签证书）</label>
          </template>
          <label class="l">暂停</label><label class="chk"><input type="checkbox" v-model="S.dlg.t.paused"> 暂停此测试</label>
        </div>
        <settings-editor :model="S.dlg.t.settings" :parent-eff="parentEffForTest" :for-test="true"></settings-editor>
        <div class="err">{{ S.dlg.err }}</div>
      </div>
      <div class="dlg-f"><button class="btn" @click="S.dlg=null">取消</button><button class="btn pri" @click="saveTest">保存</button></div>
    </div>

    <div class="dlg wide" v-if="S.dlg.type==='import'">
      <div class="dlg-h">批量导入</div>
      <div class="dlg-b">
        <div class="form">
          <label class="l">导入方式</label><span>
            <label class="chk"><input type="radio" value="add" v-model="S.dlg.mode" @change="S.dlg.preview=null"> 新增监控点</label>
            <label class="chk" style="margin-left:16px"><input type="radio" value="update" v-model="S.dlg.mode" @change="S.dlg.preview=null"> 按目标更新已有监控点（补录资产标签号 / 所属项目 / 品牌型号 / 名称）</label></span>
          <div class="full hint" v-if="S.dlg.mode==='update'">用法：先点「导出」得到表格，在 Excel 里补好「资产标签号」等列，保存后选上来。按「目标」在下面所选文件夹（含子文件夹）里找监控点，有「类型」时还要类型一致；<b>只填 IP、不填类型</b>时，这台设备上的所有监控点（ping、IP:端口、http://IP/…）一起更新。只改资产标签号、所属项目、品牌型号、名称四列，<b>空白格不改原值</b>，不新增、不删除、不移动，也不改检测设置。</div>
          <label class="l">{{ S.dlg.mode==='update' ? '在此文件夹查找' : '导入到' }}</label><select class="inp" v-model="S.dlg.folder_id"><option v-for="o in folderOptions" :value="o.id">{{ o.label }}</option></select>
          <label class="l" v-if="S.dlg.mode!=='update'">默认类型</label>
          <select v-if="S.dlg.mode!=='update'" class="inp" v-model="S.dlg.default_type" style="width:300px"><option value="">自动识别（http开头=HTTP，带端口=TCP，其余=ICMP）</option><option value="icmp">ICMP</option><option value="tcp">TCP</option><option value="http">HTTP</option></select>
          <label class="l">CSV 文件</label><span><input type="file" accept=".csv,.txt" @change="importFile"> <a class="btn sm" href="/api/import-template" download>⬇ 下载导入模板（带示例）</a> <span class="hint">用 Excel 打开填好，直接保存后选上来即可</span></span>
          <div class="full">
            <textarea class="inp" rows="10" v-model="S.dlg.text" @input="S.dlg.preview=null" placeholder="每行一个 IP 也行；或带表头的 CSV（可从 Excel 直接粘贴）：
文件夹,名称,类型,目标,间隔,失败次数,超时,慢阈值
A楼/3F机房,核心交换机,icmp,10.1.3.1,,,,
A楼/3F机房,Web服务器,tcp,10.1.3.20:443,,,,
B楼,门户网站,http,https://portal.example.com,60,3,5000,1500"></textarea>
            <div class="hint">「文件夹」按 / 分层，相对于上面选的文件夹，不存在会自动建。列名支持中文或英文（folder,asset_tag(资产标签号),project(所属项目),brand(品牌型号),name,type,target,port,interval,fail_count,timeout,slow_ms,expect,keyword）。留空的设置项继承文件夹。</div>
          </div>
          <label class="l" v-if="S.dlg.mode!=='update'">重复</label><label class="chk" v-if="S.dlg.mode!=='update'"><input type="checkbox" v-model="S.dlg.skip_dup"> 跳过同一文件夹里已存在的相同目标</label>
        </div>
        <div v-if="S.dlg.preview && S.dlg.preview.mode==='update'" class="card" style="margin:10px 0 0">预检：{{ S.dlg.preview.matched_rows }} 行找到监控点，将更新 <b>{{ S.dlg.preview.would_update }}</b> 个监控点，{{ S.dlg.preview.unchanged }} 个内容相同不用改<span v-if="S.dlg.preview.unmatched">，<span style="color:var(--down)">{{ S.dlg.preview.unmatched }} 行没找到</span></span>
          <div class="err" v-if="S.dlg.preview.errors.length">{{ S.dlg.preview.errors.join('\\n') }}</div></div>
        <div v-if="S.dlg.preview && S.dlg.preview.mode!=='update'" class="card" style="margin:10px 0 0">预检：将新增 <b>{{ S.dlg.preview.would_add }}</b> 个测试，新建 {{ S.dlg.preview.new_folders }} 个文件夹，跳过重复 {{ S.dlg.preview.skipped }} 个<span v-if="S.dlg.preview.errors.length">，<span style="color:var(--down)">{{ S.dlg.preview.errors.length }} 行有错</span></span>
          <div class="err" v-if="S.dlg.preview.errors.length">{{ S.dlg.preview.errors.join('\\n') }}</div></div>
        <div v-if="S.dlg.result && S.dlg.result.mode==='update'" class="card" style="margin:10px 0 0;border-color:var(--up)">✅ 已更新 <b>{{ S.dlg.result.updated }}</b> 个监控点，{{ S.dlg.result.unchanged }} 个内容相同未改<span v-if="S.dlg.result.unmatched">，<span style="color:var(--down)">{{ S.dlg.result.unmatched }} 行没找到</span></span>
          <div class="err" v-if="S.dlg.result.errors.length">{{ S.dlg.result.errors.join('\\n') }}</div></div>
        <div v-if="S.dlg.result && S.dlg.result.mode!=='update'" class="card" style="margin:10px 0 0;border-color:var(--up)">✅ 已导入 <b>{{ S.dlg.result.added }}</b> 个，新建 {{ S.dlg.result.new_folders }} 个文件夹，跳过 {{ S.dlg.result.skipped }} 个
          <div class="err" v-if="S.dlg.result.errors.length">{{ S.dlg.result.errors.join('\\n') }}</div></div>
        <div class="err">{{ S.dlg.err }}</div>
      </div>
      <div class="dlg-f">
        <button class="btn" @click="S.dlg=null">{{ S.dlg.result ? '关闭' : '取消' }}</button>
        <button class="btn" @click="runImport(true)" :disabled="!S.dlg.text.trim()||S.dlg.busy">预检</button>
        <button class="btn pri" @click="runImport(false)" :disabled="!S.dlg.text.trim()||S.dlg.busy||!!S.dlg.result">{{ S.dlg.busy ? '处理中…' : (S.dlg.mode==='update' ? '更新' : '导入') }}</button>
      </div>
    </div>

    <div class="dlg" v-if="S.dlg.type==='move'">
      <div class="dlg-h">移动 {{ checkedIds.length }} 个测试到</div>
      <div class="dlg-b"><select class="inp" style="width:100%" size="12" v-model="S.dlg.folder_id"><option v-for="o in folderOptions" :value="o.id">{{ o.label }}</option></select></div>
      <div class="dlg-f"><button class="btn" @click="S.dlg=null">取消</button><button class="btn pri" @click="doBatch('move',{folder_id:S.dlg.folder_id}); S.dlg=null">移动</button></div>
    </div>

    <div class="dlg" v-if="S.dlg.type==='maint'">
      <div class="dlg-h">维护模式（{{ checkedIds.length }} 个测试）</div>
      <div class="dlg-b">
        <div class="hint" style="margin-bottom:8px">维护期间不检测、不告警，到时间自动恢复监控。</div>
        <div class="form">
          <label class="l">快捷</label><span><button class="btn sm" v-for="h in [0.5,1,2,4,8,24]" @click="setMaintHours(h)" style="margin-right:4px">{{ h<1 ? '30分钟' : h+'小时' }}</button></span>
          <label class="l">维护到</label><input class="inp" type="datetime-local" v-model="S.dlg.until">
        </div>
      </div>
      <div class="dlg-f"><button class="btn" @click="doBatch('maint',{until:null}); S.dlg=null">结束维护</button><span class="sp"></span><button class="btn" @click="S.dlg=null">取消</button><button class="btn pri" @click="doBatch('maint',{until:new Date(S.dlg.until).toISOString()}); S.dlg=null">开始维护</button></div>
    </div>

    <div class="dlg" v-if="S.dlg.type==='batchset'">
      <div class="dlg-h">批量修改设置（{{ checkedIds.length }} 个测试）</div>
      <div class="dlg-b">
        <div class="hint" style="margin-bottom:8px">只改勾选的项目；选「改回继承」会去掉测试自己的覆盖值。</div>
        <div class="sets">
          <div class="row hdr" style="grid-template-columns:24px 1fr 90px 150px"><div></div><div>项目</div><div>改回继承</div><div>新值</div></div>
          <template v-for="f in SETTING_FIELDS" :key="f.k">
            <div class="row" v-if="!f.folderOnly" style="grid-template-columns:24px 1fr 90px 150px">
              <input type="checkbox" v-model="S.dlg.on[f.k]">
              <div>{{ f.label }}</div>
              <input type="checkbox" v-model="S.dlg.inherit[f.k]" :disabled="!S.dlg.on[f.k]">
              <div><label v-if="f.bool" class="chk"><input type="checkbox" v-model="S.dlg.s[f.k]" :disabled="!S.dlg.on[f.k]||S.dlg.inherit[f.k]"> 开</label>
                <span v-else><input class="inp" type="number" style="width:80px" v-model="S.dlg.s[f.k]" :disabled="!S.dlg.on[f.k]||S.dlg.inherit[f.k]"> <span class="hint">{{ f.unit }}</span></span></div>
            </div>
          </template>
        </div>
      </div>
      <div class="dlg-f"><button class="btn" @click="S.dlg=null">取消</button><button class="btn pri" @click="runBatchSet">应用</button></div>
    </div>
  </div>

  <div class="toasts">
    <div v-for="t in S.toasts" :key="t.key" class="toast" :class="'k-'+t.kind" @click="S.toasts.splice(S.toasts.indexOf(t),1)">
      <div class="t1">{{ t.title }}</div><div class="t2" v-if="t.body">{{ t.body }}</div>
    </div>
  </div>
</div>
<div v-else class="empty">加载中…</div>
`,
};

const app = createApp(App);
app.component('tree-node', TreeNode);
app.config.globalProperties.editFolder = editFolder;
app.mount('#app');

setInterval(() => { S.now = Date.now(); }, 5000);
setInterval(() => { S.tick = Date.now(); }, 1000);
setInterval(() => { if (S.authed) syncSrvTime(); }, 600000);
(async () => {
  try { connectSSE(); const all = loadAll(); all.catch(() => { }); await loadMe(); S.authed = true; await all; loadHost(); syncSrvTime(); }
  catch (e) { S.authed = false; if (es) es.close(); }
})();
