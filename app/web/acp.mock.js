/* Plain-browser mock for acp.html (only when mock.js installed the fake bridge):
 * open app/web/acp.html?session=s-acp1 directly. Streams a reply, a tool call,
 * a plan and a permission card so the page can be reviewed without the app. */
(function (w) {
  "use strict";
  if (!w.mygo || !w.mygo.__mock) return;
  var listeners = [], realOn = w.mygo.on, realCall = w.mygo.call;
  w.mygo.on = function (name, fn) { if (name === "cce.event") listeners.push(fn); return realOn.apply(w.mygo, arguments); };
  function emit(kind, data) {
    var ev = { id: "e-" + Math.random().toString(16).slice(2), kind: kind, time: new Date().toISOString(), session: "s-acp1", data: data };
    listeners.forEach(function (f) { setTimeout(function () { f(JSON.parse(JSON.stringify(ev))); }, 0); });
  }
  var S = "s-acp1", seq = 0, items = [];
  var state = { session: S, state: "idle", turn: false, queued: 0, queue: [], commands: [
      { name: "compact", description: "壓縮脈絡" }, { name: "review", description: "檢視變更", hint: "要檢視的範圍" }, { name: "init", description: "建立 AGENTS.md" }],
    modes: [{ id: "default", name: "預設" }, { id: "plan", name: "規劃" }, { id: "yolo", name: "全部允許" }], mode: "default",
    models: [{ id: "m1", name: "grok-4.7" }, { id: "m2", name: "grok-4.6" }], model: "m1",
    usage: { used: 18400, size: 200000, cost: 0.12, currency: "USD" }, pending: [], images: true, ended: false };
  function item(kind, extra) { return Object.assign({ id: "acp-" + S + "-" + (++seq), session: S, kind: kind, time: new Date().toISOString() }, extra); }
  function push(it) { var i = items.findIndex(function (x) { return x.id === it.id; }); if (i >= 0) items[i] = it; else items.push(it); emit("output.item", it); }
  function setState(s, turn) { state.state = s; state.turn = turn; emit("acp", { type: "state" }); }
  items.push(item("user", { text: "幫我把 auth/rotate.go 的 token 輪替改成可測試的介面" }));
  items.push(item("notice", { source: "thought", text: "先看現有呼叫點，再抽出 Clock 介面。", data: { thought: true } }));
  items.push(item("assistant", { text: "好的，我先讀一下 `auth/rotate.go`，確認 token 輪替目前怎麼取得時間。" }));
  items.push(item("tool", { tool: { name: "read", summary: "auth/rotate.go", status: "ok" }, data: { acp: true, toolCallId: "t0", kind: "read", status: "completed", title: "Read auth/rotate.go", locations: [{ path: "auth/rotate.go" }] } }));
  items.push(item("tool", { tool: { name: "edit", summary: "auth/rotate.go · +38 −12", status: "ok" }, data: { acp: true, toolCallId: "t1", kind: "edit", status: "completed", title: "Edit auth/rotate.go",
    diffs: [{ path: "auth/rotate.go", added: 38, removed: 12, patch: " func Rotate(s *Store) error {\n-\tnow := time.Now()\n+\tnow := s.clock.Now()\n \tif now.After(s.exp) {" }] } }));
  items.push(item("notice", { source: "plan", text: "", data: { plan: [{ content: "讀取 rotate.go", status: "completed" }, { content: "抽出 Clock 介面", status: "in_progress" }, { content: "補測試", status: "pending" }] } }));

  function reply(text) {
    setState("working", true);
    var a = item("assistant", { text: "" }), full = "收到：" + text + "\n\n我會先抽出 `Clock` 介面，然後補一個固定時間的測試。", i = 0;
    var iv = setInterval(function () {
      i += 6; a = Object.assign({}, a, { text: full.slice(0, i) }); push(a);
      if (i >= full.length) {
        clearInterval(iv);
        if (/perm|授權/.test(text)) permission(); else setState("idle", false);
      }
    }, 90);
  }
  function permission() {
    var id = "p-" + (++seq), opts = [{ optionId: "allow", name: "允許一次", kind: "allow_once" }, { optionId: "always", name: "一律允許", kind: "allow_always" }, { optionId: "reject", name: "拒絕", kind: "reject_once" }];
    var it = item("notice", { source: "permission", text: "go test -race ./auth/...", data: { permission: true, requestId: id, title: "go test -race ./auth/...", kind: "execute", detail: "在 C:/work/checkout/api 執行", options: opts, status: "pending" } });
    state.pending = [{ id: id, title: it.text, options: opts }]; push(it); setState("blocked", true);
    pendingPerm = { id: id, item: it, opts: opts };
  }
  var pendingPerm = null;
  var methods = {
    "acp.state": function () { return state; },
    "acp.prompt": function (a) { push(item("user", { text: a.text })); setTimeout(function () { reply(a.text); }, 200); return state; },
    "acp.cancel": function () { setState("idle", false); return state; },
    "acp.permission": function (a) {
      if (!pendingPerm) throw new Error("沒有待處理的授權");
      var p = pendingPerm; pendingPerm = null;
      push(Object.assign({}, p.item, { data: Object.assign({}, p.item.data, { status: a.optionId ? "selected" : "cancelled", chosen: a.optionId }) }));
      state.pending = []; setTimeout(function () { setState("idle", false); }, 300); return state;
    },
    "acp.mode": function (a) { state.mode = a.modeId; emit("acp", { type: "mode" }); return state; },
    "acp.model": function (a) { state.model = a.modelId; emit("acp", { type: "config" }); return state; },
    "acp.complete": function (a) {
      if (a.kind === "command") return state.commands.filter(function (c) { return c.name.indexOf((a.query || "").toLowerCase()) === 0; });
      var all = [{ path: "auth/rotate.go", abs: "C:\\work\\checkout\\api\\auth\\rotate.go" }, { path: "auth/session.go", abs: "C:\\work\\checkout\\api\\auth\\session.go" }, { path: "web/src/", abs: "C:\\work\\checkout\\web\\src", dir: true }];
      return all.filter(function (f) { return f.path.toLowerCase().indexOf((a.query || "").toLowerCase()) >= 0; });
    },
    "output.list": function (a) { if (a.session !== S) return realCall.call(w.mygo, "cce.Call", "output.list", a); return items; },
    "sessions.list": function () {
      return Promise.resolve(realCall.call(w.mygo, "cce.Call", "sessions.list", {})).then(function (l) {
        return (l || []).concat([{ id: S, title: "抽出 Clock 介面", agent: "grok", model: "grok-4.7", project: "p-a1", folder: "C:\\work\\checkout\\api", dir: "C:\\work\\checkout\\api", branch: "refactor/clock", state: state.state, created: new Date().toISOString() }]);
      });
    }
  };
  w.mygo.call = function (name, method, args) {
    if (name !== "cce.Call") { args = method; method = name; }
    var m = methods[String(method).replace(/^cce\./, "")];
    if (!m) return realCall.call(w.mygo, name, method, args);
    return new Promise(function (res, rej) { setTimeout(function () { try { res(m(args || {})); } catch (e) { rej(e); } }, 20); });
  };
})(window);
