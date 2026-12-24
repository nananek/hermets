package console

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nananek/hermets/internal/auth"
)

type Options struct {
	Version         string
	Node            string
	ProxyURL        string
	Routes          any
	Manager         *auth.Manager
	Broker          *auth.Broker
	TailscaleStatus func() any
	Logger          *slog.Logger
}

type Server struct {
	opts Options
	mux  *http.ServeMux
}

type snapshot struct {
	Version                string         `json:"version"`
	Node                   string         `json:"node"`
	Now                    time.Time      `json:"now"`
	ProxyURL               string         `json:"proxy_url"`
	Tailscale              any            `json:"tailscale"`
	PersistentAllowDomains []string       `json:"persistent_allow_domains"`
	Grants                 []auth.Grant   `json:"grants"`
	Pending                []auth.Request `json:"pending"`
	PendingCount           int            `json:"pending_count"`
	Routes                 any            `json:"routes"`
}

func New(opts Options) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	s := &Server{opts: opts, mux: http.NewServeMux()}
	s.mux.HandleFunc("/api/status", s.handleStatus)
	s.mux.HandleFunc("/api/grants/revoke", s.handleRevoke)
	s.mux.HandleFunc("/", s.handleIndex)
	return s.withHeaders(s.mux)
}

func (s *Server) withHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, indexHTML)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(s.snapshot())
}

func (s *Server) snapshot() snapshot {
	snap := snapshot{
		Version:  s.opts.Version,
		Node:     s.opts.Node,
		Now:      time.Now().UTC(),
		ProxyURL: s.opts.ProxyURL,
		Tailscale: map[string]any{
			"enabled": false,
		},
		Routes: s.opts.Routes,
	}
	if s.opts.TailscaleStatus != nil {
		snap.Tailscale = s.opts.TailscaleStatus()
	}
	if s.opts.Manager != nil {
		snap.PersistentAllowDomains = s.opts.Manager.StaticDomains()
		snap.Grants = s.opts.Manager.List()
	}
	if s.opts.Broker != nil {
		snap.Pending = s.opts.Broker.Pending()
		snap.PendingCount = len(snap.Pending)
	}
	return snap
}

func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.opts.Manager == nil {
		http.Error(w, "authorization manager is not configured", http.StatusInternalServerError)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var req struct {
		GrantID string `json:"grant_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	req.GrantID = strings.TrimSpace(req.GrantID)
	if req.GrantID == "" {
		http.Error(w, "grant_id is required", http.StatusBadRequest)
		return
	}
	revoked := s.opts.Manager.Revoke(req.GrantID)
	w.Header().Set("Content-Type", "application/json")
	if !revoked {
		w.WriteHeader(http.StatusNotFound)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"grant_id": req.GrantID,
		"revoked":  revoked,
	})
	if revoked {
		s.opts.Logger.Info("grant revoked from web console", "grant_id", req.GrantID)
	}
}

const indexHTML = `<!doctype html>
<html lang="ja">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>hermets gatekeeper</title>
<style>
:root { color-scheme: light; --bg: #f7f5f0; --panel: #ffffff; --ink: #24231f; --muted: #6b675d; --line: #ded9cf; --accent: #2f6f64; --danger: #a33a32; }
* { box-sizing: border-box; }
body { margin: 0; background: var(--bg); color: var(--ink); font-family: ui-sans-serif, system-ui, -apple-system, "Segoe UI", sans-serif; line-height: 1.5; }
main { max-width: 1080px; margin: 0 auto; padding: 24px 16px 48px; }
header { display: flex; flex-wrap: wrap; align-items: baseline; justify-content: space-between; gap: 8px; margin-bottom: 20px; }
h1 { font-size: 22px; margin: 0; letter-spacing: 0.01em; }
h2 { font-size: 16px; margin: 0 0 12px; }
.meta { color: var(--muted); font-size: 13px; }
.cards { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 12px; margin-bottom: 20px; }
.card, section { background: var(--panel); border: 1px solid var(--line); border-radius: 6px; padding: 14px; }
.card .label { color: var(--muted); font-size: 12px; }
.card .value { font-size: 20px; font-weight: 600; margin-top: 2px; word-break: break-word; }
section { margin-bottom: 16px; overflow-x: auto; }
table { width: 100%; border-collapse: collapse; font-size: 13px; }
th, td { text-align: left; padding: 8px 10px; border-bottom: 1px solid var(--line); vertical-align: top; }
th { color: var(--muted); font-weight: 500; white-space: nowrap; }
tr:last-child td { border-bottom: 0; }
code, .mono { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 12px; }
.empty { color: var(--muted); font-size: 13px; padding: 4px 0; }
.note { color: var(--muted); font-size: 12px; margin-top: 8px; }
button { border: 1px solid var(--line); background: var(--panel); color: var(--ink); border-radius: 4px; padding: 4px 10px; font: inherit; font-size: 12px; cursor: pointer; }
button:hover { border-color: var(--danger); color: var(--danger); }
ul.plain { list-style: none; padding: 0; margin: 0; display: flex; flex-wrap: wrap; gap: 6px; }
ul.plain li { border: 1px solid var(--line); border-radius: 4px; padding: 2px 7px; font-size: 12px; }
.error { color: var(--danger); font-size: 12px; }
</style>
</head>
<body>
<main>
<header>
  <div>
    <h1>hermets gatekeeper</h1>
    <div class="meta">Discord 承認と認証情報差し替えの状態</div>
  </div>
  <div class="meta">version <span id="version" class="mono">-</span> · node <span id="node" class="mono">-</span></div>
</header>

<div class="cards">
  <div class="card"><div class="label">Tailscale</div><div class="value" id="ts-state">-</div><div class="meta mono" id="ts-ips"></div></div>
  <div class="card"><div class="label">有効な許可</div><div class="value" id="grant-count">-</div></div>
  <div class="card"><div class="label">承認待ち</div><div class="value" id="pending-count">-</div></div>
</div>

<section>
  <h2>承認待ち</h2>
  <div id="pending-box" class="empty">読み込み中...</div>
  <div class="note">許可・拒否は Discord の承認メッセージで行います。代理人が Web から承認することはできません。</div>
</section>

<section>
  <h2>有効な許可</h2>
  <div id="grants-box" class="empty">読み込み中...</div>
</section>

<section>
  <h2>恒常許可ドメイン</h2>
  <ul id="persistent-list" class="plain"></ul>
</section>

<section>
  <h2>認証情報差し替えルート</h2>
  <div id="routes-box" class="empty">読み込み中...</div>
  <div class="note">プロキシ URL: <span id="proxy-url" class="mono">-</span></div>
</section>

<section>
  <h2>Tailscale 状態</h2>
  <div id="ts-box" class="empty">読み込み中...</div>
</section>

<div id="error" class="error"></div>
</main>
<script>
const $ = (id) => document.getElementById(id);
const fmtTime = (s) => { if (!s) return "-"; const d = new Date(s); return isNaN(d) ? s : d.toLocaleString(); };
const clear = (el) => { while (el.firstChild) el.removeChild(el.firstChild); };
function cell(row, text, cls) { const td = document.createElement("td"); if (cls) td.className = cls; td.textContent = text == null ? "" : String(text); row.appendChild(td); return td; }
function table(headers, rows) {
  const t = document.createElement("table");
  const thead = document.createElement("thead");
  const hr = document.createElement("tr");
  for (const h of headers) { const th = document.createElement("th"); th.textContent = h; hr.appendChild(th); }
  thead.appendChild(hr); t.appendChild(thead);
  const tbody = document.createElement("tbody");
  for (const r of rows) tbody.appendChild(r);
  t.appendChild(tbody); return t;
}
function emptyRow(cols, text) {
  const tr = document.createElement("tr");
  const td = cell(tr, text, "empty"); td.colSpan = cols; return tr;
}
function renderPending(items) {
  const box = $("pending-box"); clear(box); box.className = "";
  const rows = [];
  for (const p of items || []) {
    const tr = document.createElement("tr");
    cell(tr, p.id, "mono"); cell(tr, fmtTime(p.created_at)); cell(tr, (p.domains || []).join(", "));
    cell(tr, p.reason); cell(tr, p.session_id || "-", "mono");
    rows.push(tr);
  }
  if (!rows.length) rows.push(emptyRow(5, "承認待ちはありません"));
  box.appendChild(table(["ID", "作成", "ドメイン", "理由", "セッション"], rows));
}
function renderGrants(items) {
  const box = $("grants-box"); clear(box); box.className = "";
  const rows = [];
  for (const g of items || []) {
    const tr = document.createElement("tr");
    cell(tr, g.id, "mono"); cell(tr, (g.domains || []).join(", "));
    cell(tr, g.persistent ? "永続" : fmtTime(g.expires_at));
    cell(tr, g.reason || "-"); cell(tr, g.session_id || "-", "mono");
    const action = document.createElement("td");
    const btn = document.createElement("button");
    btn.type = "button"; btn.textContent = "取り消す";
    btn.addEventListener("click", () => revokeGrant(g.id));
    action.appendChild(btn); tr.appendChild(action);
    rows.push(tr);
  }
  if (!rows.length) rows.push(emptyRow(6, "有効な許可はありません"));
  box.appendChild(table(["ID", "ドメイン", "期限", "理由", "セッション", "操作"], rows));
}
function renderRoutes(routes) {
  const box = $("routes-box"); clear(box); box.className = "";
  const rows = [];
  for (const r of routes || []) {
    const tr = document.createElement("tr");
    cell(tr, r.name, "mono"); cell(tr, (r.hosts || []).join(", "));
    cell(tr, r.header, "mono"); cell(tr, r.placeholder, "mono");
    rows.push(tr);
  }
  if (!rows.length) rows.push(emptyRow(4, "登録されたルートはありません"));
  box.appendChild(table(["名前", "ホスト", "ヘッダー", "プレースホルダー"], rows));
}
function renderTailscale(ts) {
  ts = ts || {};
  $("ts-state").textContent = ts.enabled === false ? "無効" : (ts.state || "-");
  $("ts-ips").textContent = (ts.tailscale_ips || []).join(", ");
  const box = $("ts-box"); clear(box); box.className = "";
  const rows = [];
  const add = (k, v) => { const tr = document.createElement("tr"); cell(tr, k); cell(tr, v, "mono"); rows.push(tr); };
  add("enabled", ts.enabled === false ? "false" : "true");
  add("hostname", ts.hostname || "-");
  add("state", ts.state || "-");
  add("tailscale_ips", (ts.tailscale_ips || []).join(", ") || "-");
  if (ts.error) add("error", ts.error);
  box.appendChild(table(["項目", "値"], rows));
}
async function revokeGrant(id) {
  if (!confirm("許可 " + id + " を取り消しますか?")) return;
  try {
    const res = await fetch("/api/grants/revoke", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ grant_id: id }) });
    if (!res.ok) throw new Error("HTTP " + res.status);
    await refresh();
  } catch (e) { $("error").textContent = "取り消しに失敗しました: " + e.message; }
}
async function refresh() {
  try {
    const res = await fetch("/api/status", { cache: "no-store" });
    if (!res.ok) throw new Error("HTTP " + res.status);
    const d = await res.json();
    $("error").textContent = "";
    $("version").textContent = d.version || "-";
    $("node").textContent = d.node || "-";
    $("proxy-url").textContent = d.proxy_url || "-";
    $("grant-count").textContent = (d.grants || []).length;
    $("pending-count").textContent = d.pending_count || 0;
    renderPending(d.pending);
    renderGrants(d.grants);
    renderRoutes(d.routes);
    renderTailscale(d.tailscale);
    const ul = $("persistent-list"); clear(ul);
    for (const domain of d.persistent_allow_domains || []) {
      const li = document.createElement("li"); li.className = "mono"; li.textContent = domain; ul.appendChild(li);
    }
    if (!(d.persistent_allow_domains || []).length) { const li = document.createElement("li"); li.textContent = "なし"; ul.appendChild(li); }
  } catch (e) {
    $("error").textContent = "状態の取得に失敗しました: " + e.message;
  }
}
refresh();
setInterval(refresh, 5000);
</script>
</body>
</html>
`
