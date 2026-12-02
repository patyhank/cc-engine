/* Usage meter panel (docs/PLAN.md usage extension).
 * Data: cce.call("usage.get") -> {now, agents:[{agent, limits:[{window, usedPct,
 * resetsAt, resetsInSec, burnPctPerHour, estTimeToLimitSec, exhaustsBeforeReset,
 * severity}], tokensToday, tokensTodayIo, costToday, burnRatePerHour, block, model, source}]}
 * and live "usage" events (model.Event kind "usage", data = Snapshot with the
 * changed agent only). Color thresholds: ok < 70, warn < 90, err >= 90.
 * Works in a plain browser: without a bridge answer it renders demo data. */
(function (w) {
  "use strict";
  var h = w.cce.h;
  var agents = {}; /* id -> AgentUsage */
  var NAMES = { claude: "Claude Code", codex: "Codex", opencode: "opencode", grok: "Grok", agy: "Antigravity" };
  var ORDER = ["claude", "codex", "opencode", "grok", "agy"];

  function sev(p) { return p >= 90 ? "err" : p >= 70 ? "warn" : "ok"; }
  function dur(sec) {
    sec = Math.max(0, Math.floor(sec));
    var m = Math.floor(sec / 60), hh = Math.floor(m / 60), d = Math.floor(hh / 24);
    if (sec < 60) return "<1m";
    if (m < 60) return m + "m";
    if (hh < 24) return hh + "h" + w.cce.pad(m % 60) + "m";
    return d + "d" + (hh % 24) + "h";
  }
  function tok(n) { return n >= 1e6 ? (n / 1e6).toFixed(1) + "M" : n >= 1e3 ? (n / 1e3).toFixed(1) + "k" : String(n || 0); }
  /* remaining seconds until reset, recomputed from resetsAt so it ticks between updates */
  function resetsIn(l) { return l.resetsAt ? (new Date(l.resetsAt).getTime() - Date.now()) / 1000 : 0; }

  function meter(a, l) {
    var p = Math.max(0, Math.min(100, l.usedPct || 0)), s = sev(p), rin = resetsIn(l);
    var eta = "";
    if (l.exhaustsBeforeReset && l.estTimeToLimitSec > 0) eta = dur(l.estTimeToLimitSec) + " 後用完";
    else if (rin > 0) eta = "↻ " + dur(rin);
    var tip = [
      (NAMES[a.agent] || a.agent) + " " + l.window + " 額度：已用 " + p.toFixed(1) + "%",
      rin > 0 ? "重置：" + new Date(l.resetsAt).toLocaleString() + "（" + dur(rin) + " 後）" : "",
      l.burnPctPerHour > 0 ? "消耗速度：" + l.burnPctPerHour.toFixed(1) + "%/小時" : "消耗速度：資料不足",
      l.exhaustsBeforeReset ? "照目前速度 " + dur(l.estTimeToLimitSec) + " 後用完（早於重置）" : (l.burnPctPerHour > 0 ? "照目前速度可撐到重置" : ""),
      l.updatedAt ? "更新：" + w.cce.fmtTime(l.updatedAt) + "（" + (a.source || "") + "）" : ""
    ].filter(Boolean).join("\n");
    return h("div", { class: "meter", title: tip, role: "meter", "aria-valuenow": Math.round(p), "aria-valuemin": 0, "aria-valuemax": 100, "aria-label": (NAMES[a.agent] || a.agent) + " " + l.window },
      h("span", { class: "win" }, l.window),
      h("div", { class: "bar " + s }, h("i", { style: "width:" + p + "%" })),
      h("span", { class: "pct " + s }, Math.round(p) + "%"),
      h("span", { class: "eta " + (l.exhaustsBeforeReset ? s === "ok" ? "warn" : s : "") }, eta));
  }

  function agentRow(a) {
    var rows = (a.limits || []).map(function (l) { return meter(a, l); });
    var info = [];
    info.push(h("span", { title: "今日 token（含快取）；輸入+輸出：" + tok(a.tokensTodayIo) }, "今日 ", h("b", null, tok(a.tokensToday))));
    if (a.costToday > 0) info.push(h("span", { title: "依公開價格估算，僅供參考" }, "約 ", h("b", null, "$" + a.costToday.toFixed(2))));
    if (a.burnRatePerHour > 0) info.push(h("span", { title: "最近一小時的輸入+輸出 token" }, h("b", null, tok(a.burnRatePerHour)), "/h"));
    if (a.block) info.push(h("span", { title: "目前 5 小時區塊（由 transcript 推算）" }, "區塊 ", h("b", null, tok(a.block.tokens)), " ↻ " + dur((new Date(a.block.end).getTime() - Date.now()) / 1000)));
    if (!rows.length) rows.push(h("div", { class: "sub" }, "沒有額度資訊，只顯示 token"));
    return h("section", { class: "agent" },
      h("div", { class: "row" }, h("span", { class: "name" }, NAMES[a.agent] || a.agent),
        a.model ? h("span", { class: "sub mono ellipsis" }, a.model) : null),
      rows, h("div", { class: "tokens" }, info));
  }

  function render(demo) {
    var root = w.cce.clear(document.getElementById("meters"));
    var list = ORDER.filter(function (k) { return agents[k]; }).map(function (k) { return agents[k]; });
    Object.keys(agents).forEach(function (k) { if (ORDER.indexOf(k) < 0) list.push(agents[k]); });
    if (!list.length) { root.appendChild(h("div", { class: "empty" }, "尚無用量資料。啟動一個 Claude Code 或 Codex 工作階段後會出現。")); return; }
    list.forEach(function (a) { root.appendChild(agentRow(a)); });
    document.getElementById("updated").textContent = demo ? "示範資料" : w.cce.fmtTime(new Date());
  }

  function merge(snap) {
    ((snap && snap.agents) || []).forEach(function (a) { agents[a.agent] = a; });
  }

  function demoData() {
    var t = Date.now();
    return { agents: [
      { agent: "claude", model: "Opus", source: "statusline", tokensToday: 4200000, tokensTodayIo: 310000, costToday: 8.4, burnRatePerHour: 52000,
        limits: [{ window: "5h", usedPct: 62, resetsAt: new Date(t + 4332e3).toISOString(), burnPctPerHour: 38, estTimeToLimitSec: 3600, exhaustsBeforeReset: true },
                 { window: "7d", usedPct: 31, resetsAt: new Date(t + 3.5 * 864e5).toISOString(), burnPctPerHour: 0.6, estTimeToLimitSec: 0, exhaustsBeforeReset: false }] },
      { agent: "codex", source: "codex", tokensToday: 900000, tokensTodayIo: 120000, costToday: 0, burnRatePerHour: 0,
        limits: [{ window: "7d", usedPct: 94, resetsAt: new Date(t + 2 * 864e5).toISOString(), burnPctPerHour: 2, estTimeToLimitSec: 10800, exhaustsBeforeReset: true }] },
      { agent: "opencode", source: "transcript", tokensToday: 120000, tokensTodayIo: 40000, costToday: 0.9, burnRatePerHour: 12000, limits: [] }
    ] };
  }

  function load(force) {
    return w.cce.call("usage.get", { force: !!force }).then(function (s) {
      if (w.cce.mock && !(s && s.agents)) throw new Error("mock bridge has no usage.get");
      agents = {}; merge(s); render(false);
    }, function () {
      agents = {}; merge(demoData()); render(true); /* no bridge answer: plain-browser demo */
    });
  }

  document.getElementById("refresh").addEventListener("click", function () { load(true); });
  w.cce.onEvent(function (ev) {
    if (ev.kind !== "usage") return;
    merge(ev.data); render(false);
  });
  load(false);
  setInterval(function () { render(false); }, 15000);   /* countdowns tick */
  setInterval(function () { load(false); }, 30000);
})(window);
