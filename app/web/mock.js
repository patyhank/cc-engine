/* Fake bridge with realistic sample data (Traditional Chinese). Active only
 * when window.mygo is missing, so every page works from a plain browser:
 *   open app/web/output.html  or  panel.html?view=tasks  directly. */
/* Every page loads this first: keep the last JS errors for diagnostics
 * (read with window.__cceErrors, e.g. through the host's Page.Eval). */
(function (w) {
  w.__cceErrors = w.__cceErrors || [];
  w.addEventListener("error", function (e) { w.__cceErrors.push(String(e.message) + " @" + (e.filename || "") + ":" + (e.lineno || 0)); });
  w.addEventListener("unhandledrejection", function (e) { w.__cceErrors.push("unhandled: " + String(e.reason && e.reason.message || e.reason)); });
})(window);
/* iframes (extension pages) get no bridge from the host: borrow the same-origin parent's. */
(function (w) {
  if (!w.mygo) { try { if (w.parent !== w && w.parent.mygo) w.mygo = w.parent.mygo; } catch (e) {} }
})(window);
(function (w) {
  "use strict";
  if (w.mygo) return;
  var now = Date.now();
  var min = function (n) { return new Date(now - n * 60000).toISOString(); };
  var b64 = function (s) {
    var bytes = new TextEncoder().encode(s), bin = "";
    for (var i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
    return btoa(bin);
  };
  var seq = 100;
  var nid = function (p) { return p + "-" + (++seq).toString(16).padStart(12, "0"); };
  var listeners = {};
  function emit(kind, extra) {
    var ev = Object.assign({ id: nid("e"), kind: kind, time: new Date().toISOString(), source: "mock" }, extra);
    (listeners["cce.event"] || []).forEach(function (f) { setTimeout(function () { f(JSON.parse(JSON.stringify(ev))); }, 0); });
  }

  var projects = [
    { id: "p-a1", name: "結帳系統", created: min(9000), folders: [
      { path: "C:\\work\\checkout\\api", name: "api", isGit: true },
      { path: "C:\\work\\checkout\\web", name: "web", isGit: true },
      { path: "C:\\work\\checkout\\docs", name: "docs", isGit: false }] },
    { id: "p-b2", name: "蒟蒻工具箱", created: min(20000), folders: [
      { path: "C:\\work\\konjac\\app", name: "app", isGit: true },
      { path: "C:\\work\\konjac\\bot-ext", name: "bot-ext", isGit: true }] }
  ];
  var agents = [
    { id: "claude", name: "Claude Code", installed: true, version: "2.1.330", loggedIn: "yes", models: ["opus", "sonnet", "haiku"] },
    { id: "codex", name: "Codex", installed: true, version: "0.140.0", loggedIn: "yes", models: ["gpt-5", "gpt-5-codex"] },
    { id: "opencode", name: "OpenCode", installed: true, version: "1.4.2", loggedIn: "expiring", models: ["anthropic/claude-sonnet", "openai/gpt-5"] },
    { id: "grok", name: "Grok", installed: true, version: "0.9.1", loggedIn: "yes", models: ["grok-4.7-build"] },
    { id: "agy", name: "Antigravity", installed: false, loggedIn: "unknown" }
  ];
  var sessions = [
    { id: "s-1", title: "併發登出", agent: "claude", model: "opus", project: "p-a1", folder: "C:\\work\\checkout\\api", dir: "C:\\Users\\me\\.cce\\wt\\api\\fix-concurrent-logout", worktree: "fix-concurrent-logout", branch: "fix/concurrent-logout", task: "t-1", state: "working", created: min(95) },
    { id: "s-2", title: "重構 session 儲存", agent: "codex", model: "gpt-5", project: "p-a1", folder: "C:\\work\\checkout\\api", dir: "C:\\work\\checkout\\api", state: "idle", created: min(300) },
    { id: "s-3", title: "調整面板色彩", agent: "grok", model: "grok-4.7-build", project: "p-b2", folder: "C:\\work\\konjac\\app", dir: "C:\\work\\konjac\\app", state: "blocked", task: "t-5", created: min(40) }
  ];
  var hp = function (o) { return Object.assign({ summary: "", files: [], logs: [], artifacts: [], images: [] }, o); };
  var tasks = [
    { id: "t-1", depth: 0, title: "修正併發登出競態", goal: "同一使用者同時從兩個裝置登出時，refresh token 輪替會互相覆蓋，導致其中一個裝置仍能續期。請在 auth/rotate.go 加上樂觀鎖並補測試。", doneWhen: "go test -race ./auth/... 全數通過，且新增的競態測試在修正前會失敗。", agent: "claude", model: "opus", mode: "interactive", worktree: "fix-concurrent-logout", project: "p-a1", folder: "C:\\work\\checkout\\api", dir: "C:\\Users\\me\\.cce\\wt\\api\\fix-concurrent-logout", session: "s-1", state: "running",
      handoff: hp({ summary: "使用者回報登出後舊 token 仍可使用，重現於雙裝置同時登出。" }), created: min(95), updated: min(2),
      supplements: [
        { id: "u-1", text: "注意 Redis 版本是 6.2，不要用 7 才有的指令。", images: [], interrupt: false, sent: true, created: min(60) },
        { id: "u-2", text: "測試請用 table-driven 寫法，並涵蓋 3 個以上併發數。", images: [], interrupt: false, sent: false, created: min(3) }] },
    { id: "t-2", parent: "t-1", depth: 1, title: "補 rotate 競態測試", goal: "為 auth/rotate.go 補上 -race 測試。", doneWhen: "測試涵蓋雙裝置同時輪替。", agent: "codex", model: "gpt-5", mode: "headless", worktree: "test-rotate-race", project: "p-a1", folder: "C:\\work\\checkout\\api", dir: "C:\\Users\\me\\.cce\\wt\\api\\test-rotate-race", state: "queued", handoff: hp({ summary: "沿用父任務的修正方向。", files: [{ path: "auth/rotate.go", startLine: 40, endLine: 88 }] }), created: min(30), updated: min(30), supplements: [] },
    { id: "t-3", parent: "t-1", depth: 1, title: "更新登出 API 文件", goal: "docs/api/logout.md 補上併發行為說明。", agent: "claude", model: "sonnet", mode: "headless", project: "p-a1", folder: "C:\\work\\checkout\\docs", dir: "C:\\work\\checkout\\docs", state: "done", result: "已更新 docs/api/logout.md，新增「併發登出」一節與時序圖。", handoff: hp({}), created: min(80), updated: min(55), supplements: [] },
    { id: "t-4", depth: 0, title: "重構 session 儲存層", goal: "把 session 儲存從 map+mutex 換成可替換的 Store 介面，為之後接 Redis 做準備。先不改行為。", doneWhen: "現有測試全數通過；新增 Store 介面與記憶體實作。", agent: "codex", model: "gpt-5", mode: "interactive", worktree: "refactor-session-store", project: "p-a1", folder: "C:\\work\\checkout\\api", dir: "C:\\work\\checkout\\api", state: "proposed", proposedBy: "s-1",
      handoff: hp({ summary: "目前 auth/session.go 直接持有 map[string]*Session 與 sync.RWMutex，測試很難替換。先前的修正（併發登出）也卡在這個結構。", files: [{ path: "auth/session.go", startLine: 1, endLine: 120 }, { path: "auth/rotate.go" }, { path: "web/src/api/session.ts", startLine: 12, endLine: 40 }], logs: ["WARNING: DATA RACE\nWrite at 0x00c0001a2080 by goroutine 14:\n  auth.(*Store).Rotate()\n      auth/rotate.go:57 +0x1c4", "FAIL\tcheckout/auth\t1.204s"], artifacts: ["a-1"] }), created: min(1), updated: min(1), supplements: [] },
    { id: "t-5", depth: 0, title: "調整面板色彩", goal: "讓深色主題的對比符合 WCAG AA。", agent: "grok", model: "grok-4.7-build", mode: "interactive", project: "p-b2", folder: "C:\\work\\konjac\\app", dir: "C:\\work\\konjac\\app", session: "s-3", state: "blocked", handoff: hp({ summary: "設計稿與實作有落差。" }), created: min(40), updated: min(6), supplements: [] },
    { id: "t-6", parent: "t-5", depth: 1, title: "盤點未達標的顏色", goal: "列出對比低於 4.5:1 的 token。", agent: "opencode", model: "openai/gpt-5", mode: "headless", project: "p-b2", folder: "C:\\work\\konjac\\app", dir: "C:\\work\\konjac\\app", state: "failed", result: "opencode 登入已過期，請重新登入後再試。", handoff: hp({}), created: min(35), updated: min(30), supplements: [] }
  ];

  var svg = '<svg xmlns="http://www.w3.org/2000/svg" width="480" height="220" viewBox="0 0 480 220"><rect width="480" height="220" fill="#202020"/><g stroke="#3D3D3D"><path fill="none" d="M40 20V180H450"/></g><polyline fill="none" stroke="#FF99A4" stroke-width="2" points="40,160 100,150 160,120 220,60 280,90 340,140 400,150 450,148"/><polyline fill="none" stroke="#6CCB5F" stroke-width="2" points="40,170 100,168 160,166 220,165 280,168 340,167 400,166 450,167"/><text x="48" y="36" fill="#F3F3F3" font-size="12" font-family="sans-serif">登出錯誤率（修正前紅 / 修正後綠）</text></svg>';
  var html1 = '<!doctype html><html><head><meta charset="utf-8"><style>body{font-family:system-ui;background:#fff;color:#111;margin:0;padding:24px}.card{max-width:320px;border:1px solid #ccc;border-radius:6px;padding:16px}h2{margin:0 0 12px}input{width:100%;padding:6px;margin:4px 0 10px;box-sizing:border-box}button{padding:6px 14px}</style></head><body><div class="card"><h2>登入</h2><label>電子郵件<input id="mail" placeholder="you@example.com"></label><label>密碼<input id="pw" type="password"></label><button id="go">登入</button><p id="msg" style="color:#b00"></p></div><script>document.getElementById("go").onclick=function(){document.getElementById("msg").textContent="（原型）密碼錯誤，剩 2 次嘗試";};<\/script></body></html>';
  var md1 = "# 競態根因分析\n\n登出時 refresh token 輪替有 **check-then-act** 競態：\n\n1. 裝置 A 讀到 token 版本 *v7*\n2. 裝置 B 讀到 token 版本 *v7*\n3. A、B 各自寫入 v8，後寫的覆蓋先寫的\n\n## 影響\n\n| 情境 | 結果 |\n|---|---|\n| 單裝置登出 | 正常 |\n| 雙裝置同時登出 | 其中一個仍可續期 |\n\n## 建議修正\n\n- 在 " + "`Rotate()`" + " 以版本號做樂觀鎖\n- 衝突時重試最多 3 次\n- [ ] 補 table-driven 競態測試\n\n" + "```go\nfunc (s *Store) Rotate(id string) error {\n\tfor i := 0; i < 3; i++ {\n\t\tif s.casVersion(id) {\n\t\t\treturn nil\n\t\t}\n\t}\n\treturn ErrConflict\n}\n```" + "\n\n> 重現步驟見 docs/repro.md。\n";
  var md0 = "# 競態根因分析\n\n登出時 refresh token 輪替有競態，兩個裝置可能互相覆蓋。\n\n## 建議修正\n\n- 加鎖\n";
  var mermaid1 = "stateDiagram-v2\n  [*] --> Active\n  Active --> Rotating: refresh\n  Rotating --> Active: ok\n  Rotating --> Conflict: version mismatch\n  Conflict --> Rotating: retry (<=3)\n  Conflict --> Revoked: give up\n  Active --> Revoked: logout\n  Revoked --> [*]\n";
  var plan1 = "# 修復計畫\n\n目標：讓雙裝置同時登出不再留下有效 token。\n\n## 步驟\n\n1. [x] 重現競態並寫成失敗測試\n2. [x] 在 Store 加入版本欄位\n3. [ ] 以 CAS 實作 Rotate 並重試\n4. [ ] 跑 " + "`go test -race ./auth/...`" + "\n5. [ ] 更新 docs/api/logout.md\n\n## 風險\n\n- Redis 6.2 沒有 7.x 的新指令，必須用 WATCH/MULTI\n";
  function ver(n, files, author, note, ago) { var f = {}; Object.keys(files).forEach(function (k) { f[k] = typeof files[k] === "string" && k !== "image" ? b64(files[k]) : b64(files[k]); }); return { n: n, files: f, author: author, note: note, created: min(ago) }; }
  var artifacts = [
    { id: "a-1", kind: "markdown", title: "競態根因分析", project: "p-a1", session: "s-1", task: "t-1", created: min(70), updated: min(12),
      versions: [ver(1, { index: md0 }, "claude", "初稿", 70), ver(2, { index: md1 }, "claude", "補上時序與程式碼", 12)],
      comments: [
        { id: "c-1", version: 1, anchor: "line:7-7", text: "只寫「加鎖」太粗，請說明用哪種鎖。", sent: true, created: min(40) },
        { id: "c-2", version: 2, anchor: "line:16-16", text: "重試次數請改成可設定。", sent: false, created: min(5) }] },
    { id: "a-2", kind: "html", title: "登入流程原型", project: "p-a1", session: "s-1", created: min(50), updated: min(50), versions: [ver(1, { index: html1 }, "claude", "", 50)], comments: [] },
    { id: "a-3", kind: "mermaid", title: "token 狀態圖", project: "p-a1", session: "s-1", created: min(45), updated: min(30), versions: [ver(1, { index: mermaid1 }, "claude", "", 45)], comments: [] },
    { id: "a-4", kind: "image", title: "登出錯誤率", project: "p-a1", session: "s-2", created: min(20), updated: min(20), versions: [ver(1, { index: svg }, "ext.rootcause", "", 20)], comments: [] },
    { id: "a-5", kind: "plan", title: "修復計畫", project: "p-a1", session: "s-1", created: min(15), updated: min(15), versions: [ver(1, { index: plan1 }, "claude", "", 15)], comments: [] },
    { id: "a-6", kind: "markdown", title: "對比度盤點", project: "p-b2", session: "s-3", created: min(8), updated: min(8), versions: [ver(1, { index: "# 對比度盤點\n\n- accent on pane：9.1:1\n- muted on surface：4.2:1（未達標）\n" }, "grok", "", 8)], comments: [] }
  ];

  var out = {};
  function oi(kind, o) { return Object.assign({ id: nid("o"), session: "s-1", kind: kind, time: new Date().toISOString() }, o); }
  out["s-1"] = [
    oi("user", { time: min(94), text: "登出有時候不會讓舊 token 失效，幫我查一下" }),
    oi("assistant", { time: min(93), text: "我先看 **auth** 模組的登出與輪替流程。" }),
    oi("tool", { time: min(93), tool: { name: "Read", summary: "auth/logout.go", status: "ok" } }),
    oi("tool", { time: min(92), tool: { name: "Grep", summary: "Rotate\\(", status: "ok" } }),
    oi("tool", { time: min(91), tool: { name: "Read", summary: "auth/rotate.go", status: "ok" } }),
    oi("assistant", { time: min(90), text: "找到了，" + "`Rotate()`" + " 是 *check-then-act*：\n\n1. 讀版本號\n2. 計算新 token\n3. 寫回\n\n兩個裝置同時進來會互相覆蓋。我來加上版本號的樂觀鎖並補一個 " + "`-race`" + " 測試。\n\n" + "```go\nfunc (s *Store) Rotate(id string) error {\n\tfor i := 0; i < 3; i++ {\n\t\tif s.casVersion(id) {\n\t\t\treturn nil\n\t\t}\n\t}\n\treturn ErrConflict\n}\n```" }),
    oi("tool", { time: min(88), tool: { name: "Edit", summary: "auth/rotate.go · +38 −12", status: "ok" } }),
    oi("tool", { time: min(86), tool: { name: "Bash", summary: "go test -race ./auth/...", status: "error" } }),
    oi("notice", { time: min(85), source: "ext.rootcause", text: "測試失敗在 rotate_test.go:57，但你只改了症狀？建議先確認競態的根因再繼續（Ctrl+Shift+R 追根因）。" }),
    oi("artifact", { time: min(70), ref: "a-1", text: "競態根因分析" }),
    oi("assistant", { time: min(12), text: "分析已整理成成品，見右側面板。\n\n| 情境 | 結果 |\n|---|---|\n| 單裝置登出 | 正常 |\n| 雙裝置同時登出 | 其中一個仍可續期 |\n\n重構 session 儲存層會讓修正更乾淨，我建議把它分出去給別的 agent。" }),
    oi("handoff", { time: new Date().toISOString(), ref: "t-4", text: "重構 session 儲存層",
      data: { problem: "auth/session.go 直接持有 map 與 mutex，競態無法用單元測試穩定重現", autoSendSeconds: 15, deadline: new Date(now + 15000).toISOString(), isolate: true, branch: "refactor/session-store" } })
  ];
  out["s-2"] = [oi("user", { session: "s-2", text: "把 session 存放抽成介面" }), oi("assistant", { session: "s-2", text: "好，先列出現有呼叫點。" })];
  out["s-3"] = [oi("user", { session: "s-3", text: "對比度不夠，幫我盤點" }), oi("notice", { session: "s-3", source: "core", text: "等待授權：Bash node scripts/contrast.js" })];

  function find(arr, id) { return arr.filter(function (x) { return x.id === id; })[0]; }
  function clone(x) { return JSON.parse(JSON.stringify(x)); }
  function stripBodies(a) { var c = clone(a); c.versions.forEach(function (v) { v.files = {}; }); return c; }
  function setTask(t, patch) { Object.assign(t, patch, { updated: new Date().toISOString() }); emit("task", { task: t.id, data: clone(t) }); }
  var held = {};  var holdTimer = setInterval(function () {
    var h = find(tasks, "t-4");
    if (h && h.state === "proposed" && !held["t-4"] && Date.now() > now + 15000) {
      setTask(h, { state: "running", session: "s-4" }); clearInterval(holdTimer);
    }
  }, 500);

  var methods = {
    "projects.list": function () { return clone(projects); },
    "sessions.list": function () { return clone(sessions); },
    "agents.list": function () { return clone(agents); },
    "agents.models": function (a) {
      var m = { claude: [{ id: "opus", label: "Claude Opus 5.5", detail: "claude-opus-5-5", default: true }, { id: "sonnet", label: "Claude Sonnet 5.5", detail: "claude-sonnet-5-5" }, { id: "haiku", label: "Claude Haiku 5.5", detail: "claude-haiku-5-5" }] };
      return m[a.agent] || ((agents.filter(function (x) { return x.id === a.agent; })[0] || {}).models || []).map(function (id) { return { id: id, label: id }; });
    },
    "output.list": function (a) { var l = out[a.session] || []; return clone(a.limit ? l.slice(-a.limit) : l); },
    "tasks.list": function (a) { return clone(tasks.filter(function (t) { return !a.project || t.project === a.project; })); },
    "tasks.get": function (a) { var t = find(tasks, a.id); if (!t) throw new Error("找不到任務"); return clone(t); },
    "tasks.hold": function (a) { held[a.id] = true; return {}; },
    "tasks.confirm": function (a) {
      var t = find(tasks, a.id), e = a.edit || {};
      ["title", "goal", "doneWhen", "agent", "model", "mode"].forEach(function (k) { if (e[k] != null) t[k] = e[k]; });
      if (e.handoff) t.handoff = Object.assign(t.handoff, e.handoff);
      if (e.isolate === false) t.worktree = "";
      setTask(t, { state: "running", session: "s-4" });
      return clone(t);
    },
    "tasks.permission": function (a) { var t = find(tasks, a.id); setTask(t, { permissions: [], state: "running" }); return {}; },
    "tasks.cancel": function (a) { setTask(find(tasks, a.id), { state: "cancelled" }); return {}; },
    "tasks.supplement": function (a) {
      var t = find(tasks, a.id);
      t.supplements.push({ id: nid("u"), text: a.text, images: a.images || [], interrupt: !!a.interrupt, sent: !!a.interrupt, created: new Date().toISOString() });
      setTask(t, {}); return {};
    },
    "artifacts.list": function (a) {
      return clone(artifacts.filter(function (x) { return (!a.project || x.project === a.project) && (!a.session || x.session === a.session); }).map(stripBodies));
    },
    "artifacts.get": function (a) { var x = find(artifacts, a.id); if (!x) throw new Error("找不到成品"); return clone(x); },
    "artifacts.comment": function (a) {
      var x = find(artifacts, a.id);
      x.comments.push({ id: nid("c"), version: a.version, anchor: a.anchor || "", text: a.text, images: a.images || [], sent: false, created: new Date().toISOString() });
      x.updated = new Date().toISOString(); emit("artifact", { data: stripBodies(x) }); return {};
    },
    "artifacts.send": function (a) {
      var x = find(artifacts, a.id);
      x.comments.forEach(function (c) { c.sent = true; });
      emit("artifact", { data: stripBodies(x) });
      setTimeout(function () {
        var v = x.versions[x.versions.length - 1];
        var text = w.atob(v.files.index || "");
        if (x.kind === "markdown") {
          x.versions.push({ n: v.n + 1, files: { index: b64(decodeURIComponent(escape(text)) + "\n## 重試設定\n\n重試次數改為設定檔可調（預設 3）。\n") }, author: a.target.agent, note: "依留言修改", created: new Date().toISOString() });
          x.updated = new Date().toISOString(); emit("artifact", { data: stripBodies(x) });
        }
      }, 1800);
      return {};
    },
    "attachments.save": function () { return { path: "C:\\Users\\me\\.cce\\attachments\\mock\\img-" + (++seq) + ".png" }; },
    "ui.focusSession": function (a) { console.log("[mock] focusSession", a.id); return {}; },
    "ui.openArtifact": function (a) { console.log("[mock] openArtifact", a.id); return {}; },
    "ext.views": function () { return []; },
    "ext.kinds": function () { return []; },
    "ext.call": function (a) { throw new Error("mock: 沒有擴充 " + (a && a.ext)); }
  };

  /* MCP management (internal/mcpconf bindings) */
  var mcpServers = [
    { name: "filesystem", transport: "stdio", command: "npx", args: ["-y", "@modelcontextprotocol/server-filesystem", "C:\\work"], env: {}, enabled: true, agents: [], projects: [], source: "cce" },
    { name: "github", transport: "http", url: "https://api.githubcopilot.com/mcp/", headers: { Authorization: "Bearer ghp_mockmockmock1234" }, enabled: true, agents: ["claude", "codex"], projects: [], source: "匯入自 Claude Code" },
    { name: "postgres", transport: "stdio", command: "uvx", args: ["mcp-server-postgres", "--readonly"], env: { DATABASE_URL: "postgres://app:s3cret@localhost/checkout", PGAPIKEY: "k-12345" }, enabled: false, agents: [], projects: ["p-a1"], source: "匯入自 Codex" },
    { name: "docs-search", transport: "sse", url: "http://localhost:8931/sse", headers: {}, enabled: true, agents: [], projects: ["p-a1", "p-b2"], source: "cce" }
  ];
  var mcpCands = [
    { name: "filesystem", agent: "claude", transport: "stdio", command: "npx", args: ["-y", "@modelcontextprotocol/server-filesystem"], imported: true },
    { name: "playwright", agent: "claude", transport: "stdio", command: "npx", args: ["@playwright/mcp@latest"] },
    { name: "sentry", agent: "claude", transport: "http", url: "https://mcp.sentry.dev/mcp" },
    { name: "context7", agent: "codex", transport: "stdio", command: "npx", args: ["-y", "@upstash/context7-mcp"] },
    { name: "memory", agent: "opencode", transport: "stdio", command: "npx", args: ["-y", "@modelcontextprotocol/server-memory"] }
  ];
  methods["mcp.list"] = function () { return clone(mcpServers); };
  methods["mcp.save"] = function (a) {
    var s = clone(a.server || a), i = mcpServers.findIndex(function (x) { return x.name === s.name; });
    delete s.server; if (i >= 0) mcpServers[i] = s; else mcpServers.push(s); emit("mcp", {}); return clone(s);
  };
  methods["mcp.delete"] = function (a) { mcpServers = mcpServers.filter(function (x) { return x.name !== a.name; }); emit("mcp", {}); return {}; };
  methods["mcp.candidates"] = function () { return clone(mcpCands); };
  methods["mcp.import"] = function (a) {
    (a.names || []).forEach(function (n) {
      var c = mcpCands.filter(function (x) { return x.name === n; })[0];
      if (c && !mcpServers.some(function (x) { return x.name === n; })) {
        mcpServers.push({ name: c.name, transport: c.transport, command: c.command, args: c.args, url: c.url, env: {}, headers: {}, enabled: true, agents: [], projects: [], source: "匯入自 " + c.agent });
        c.imported = true;
      }
    }); emit("mcp", {}); return {};
  };
  methods["mcp.sessionServers"] = function (a) {
    return mcpServers.filter(function (s) { return s.enabled; }).map(function (s) { return { name: s.name, transport: s.transport, status: s.name === "docs-search" ? "failed" : "connected" }; });
  };

  w.mygo = {
    __mock: true,
    /* real bridge: call("cce.Call", method, args); the old call("cce.<method>", args) shape still works */
    call: function (name, method, args) {
      if (name !== "cce.Call") { args = method; method = name; }
      name = method;
      return new Promise(function (res, rej) {
        setTimeout(function () {
          var m = methods[name.replace(/^cce\./, "")];
          if (!m) return rej(new Error("mock: 未實作 " + name));
          try { res(m(args || {})); } catch (e) { rej(e); }
        }, 25);
      });
    },
    on: function (name, fn) { (listeners[name] = listeners[name] || []).push(fn); return function () { listeners[name] = listeners[name].filter(function (f) { return f !== fn; }); }; }
  };

  /* simulated live output on s-1 */
  function push(item) { out[item.session].push(item); emit("output.item", { session: item.session, data: item }); }
  setTimeout(function () { push(oi("tool", { tool: { name: "Read", summary: "auth/session.go", status: "running" } })); }, 4000);
  setTimeout(function () { push(oi("assistant", { text: "我看過 " + "`session.go`" + " 了，等你確認上面的交接卡片後會繼續。" })); }, 6500);
})(window);
