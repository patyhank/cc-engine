(function () {
  "use strict";
  var h = cce.h;
  var feed = document.getElementById("feed"), jump = document.getElementById("jump");
  var session = cce.q.get("session") || "";
  var stick = true;
  var rows = {}, order = [], cards = {}, unseen = 0, agents = [], sessionInfo = {};

  var GLYPH = { read: "◧", view: "◧", ls: "◧", list_dir: "◧", grep: "⌕", glob: "⌕", search: "⌕", websearch: "⌕", edit: "✎", write: "✎", multiedit: "✎", apply_patch: "✎", bash: "▸", shell: "▸", powershell: "▸" };
  function toolIcon(name) {
    var n = (name || "").toLowerCase();
    if (/bash|shell|exec|run|command/.test(n)) return "terminal";
    if (/edit|write|patch|apply|update/.test(n)) return "pencil";
    if (/grep|glob|search|find|list/.test(n)) return "search";
    if (/read|view|open|cat/.test(n)) return "file-text";
    if (/web|fetch|http|browse/.test(n)) return "globe";
    return "terminal";
  }
  function glyph(name) { var n = (name || "").toLowerCase(); return GLYPH[n] || (n.indexOf("edit") >= 0 ? "✎" : "⎔"); }
  function atBottom() { return feed.scrollHeight - feed.scrollTop - feed.clientHeight < 48; }
  function toBottom() { feed.scrollTop = feed.scrollHeight; }
  function agentName(id) { return cce.agentName(id, agents); }

  function who(kind, it) {
    var prev = order.length ? rows[order[order.length - 1]] : null;
    if (prev && prev.item.kind === kind) return null;
    return h("div", { class: "who" }, (kind === "user" ? "你" : agentName(sessionInfo.agent || "claude")) + " · " + cce.fmtTime(it.time));
  }

  function build(it) { var el = buildRow(it); if (el && el.dataset) el.dataset.rid = it.id; return el; }
  function buildRow(it) {
    switch (it.kind) {
      case "user": return h("div", { class: "msg user" }, who("user", it), h("div", { class: "body" }, it.text || ""));
      case "assistant": {
        var b = h("div", { class: "body md", html: md.render(it.text || "") });
        md.hydrate(b);
        return h("div", { class: "msg assistant" }, who("assistant", it), b);
      }
      case "tool": {
        var t = it.tool || {};
        var row = h("div", { class: "tool " + (t.status || ""), tabindex: "0", role: "button", "aria-expanded": "false", title: t.summary || "" },
          h("span", { class: "g" }, cce.icon(toolIcon(t.name))), h("span", { class: "nm" }, t.name || "tool"),
          h("span", { class: "sm ellipsis" }, t.summary || ""),
          t.status && t.status !== "ok" ? h("span", { class: "dot s-" + (t.status === "error" ? "error" : "running"), title: t.status }) : null,
          h("span", { class: "tm" }, cce.fmtTime(it.time)));
        var detail = null;
        var toggle = function () {
          var open = row.getAttribute("aria-expanded") === "true";
          row.setAttribute("aria-expanded", String(!open));
          if (open && detail) { detail.remove(); detail = null; return; }
          detail = h("div", { class: "tooldetail" }, (t.name || "") + "\n" + (t.summary || "") + (t.status ? "\n狀態：" + t.status : ""));
          row.after(detail);
        };
        row.addEventListener("click", toggle);
        row.addEventListener("keydown", function (e) { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); toggle(); } });
        return row;
      }
      case "notice":
        return h("div", { class: "notice", role: "note" }, h("span", { class: "src" }, it.source || "通知"), h("div", { class: "md", html: md.render(it.text || "") }));
      case "artifact":
        return h("div", { class: "achip" }, h("button", { type: "button", onclick: function () { cce.openArtifact(it.ref); } },
          h("span", { class: "ic" }, "▣"), h("span", {}, it.text || "成品"), h("span", { class: "dim" }, "在面板開啟")));
      case "handoff": {
        var c = cce.handoffCard(it); cards[it.id] = c; return c.el;
      }
    }
    return h("div", { class: "dim" }, it.kind);
  }

  function upsert(it, quiet) {
    if (it.session && session && it.session !== session) return;
    var old = rows[it.id], follow = stick;
    if (old) {
      if (it.kind === "handoff" && cards[it.id]) { cards[it.id].update(it); old.item = it; return; }
      var open = old.el.nextElementSibling && old.el.nextElementSibling.className === "tooldetail";
      if (open) old.el.nextElementSibling.remove();
      var el = build(it);
      old.el.replaceWith(el);
      old.el = el; old.item = it;
      return;
    }
    var empty = feed.querySelector(".empty"); if (empty) empty.remove();
    var el2 = build(it);
    rows[it.id] = { el: el2, item: it };
    order.push(it.id);
    feed.appendChild(el2);
    document.getElementById("scount").textContent = order.length + " 則";
    if (quiet) return;
    if (follow || it.kind === "user") { toBottom(); requestAnimationFrame(toBottom); stick = true; }
    else { unseen++; jump.textContent = "↓ " + unseen + " 則新訊息"; jump.classList.remove("hidden"); }
  }

  feed.addEventListener("scroll", function () {
    stick = atBottom();
    if (stick) { unseen = 0; jump.classList.add("hidden"); }
  });
  jump.addEventListener("click", function () { toBottom(); feed.focus(); });

  function header() {
    cce.call("sessions.list").then(function (list) {
      var s = (list || []).filter(function (x) { return x.id === session; })[0];
      if (!s) return;
      sessionInfo = s;
      document.getElementById("stitle").textContent = s.title || "輸出";
      document.title = "輸出 · " + (s.title || "");
      var dot = document.getElementById("sdot"); dot.className = "dot s-" + s.state; dot.title = cce.stateLabel[s.state] || s.state;
      var meta = document.getElementById("smeta");
      meta.textContent = agentName(s.agent) + (s.model ? " · " + s.model : ""); meta.classList.remove("hidden");
      var br = document.getElementById("sbranch");
      if (s.branch) { br.textContent = "⎇ " + s.branch; br.classList.remove("hidden"); } else br.classList.add("hidden");
    }, function () {});
  }

  function start() {
    Promise.all([cce.agents(), session ? Promise.resolve() : cce.call("sessions.list").then(function (l) { if (l && l[0]) session = l[0].id; })])
      .then(function (r) {
        agents = r[0] || [];
        header();
        return session ? cce.call("output.list", { session: session, limit: 300 }) : [];
      }).then(function (items) {
        if (!items || !items.length) feed.appendChild(h("div", { class: "empty" }, "還沒有輸出。在下方的終端機開始對話吧。"));
        (items || []).forEach(function (it) { upsert(it, true); });
        toBottom(); setTimeout(function () { if (stick) toBottom(); }, 300);
      }).catch(function (e) { feed.appendChild(h("div", { class: "empty" }, "讀取輸出失敗：" + (e && e.message || e))); });

    cce.onEvent(function (ev) {
      if (ev.kind === "output.item" && ev.data) { if (!ev.session || ev.session === session) upsert(ev.data, false); }
      else if (ev.kind === "task" && ev.data) { Object.keys(cards).forEach(function (k) { cards[k].onTask(ev.data); }); }
      else if (ev.kind.indexOf("session.") === 0 && (!ev.session || ev.session === session)) header();
    });
  }
  /* 交給議會: a floating button for the selected text, or the hovered message. */
  var fab = h("button", { type: "button", class: "council-fab hidden", title: "以這段文字開議會" }, cce.icon("users"), h("span", {}, "交給議會"));
  document.body.appendChild(fab);
  var fabText = "", hoverEl = null, hideT = 0;
  fab.addEventListener("mousedown", function (e) { e.preventDefault(); });
  fab.addEventListener("click", function () {
    var text = fabText; fab.classList.add("hidden");
    if (!text) return;
    cce.guard(cce.call("ext.call", { ext: "ext.council", view: "", method: "fromSession", args: { session: session, project: sessionInfo.project || "", selection: text } }), "已在議會面板填入問題與背景")
      .then(function () { var s = window.getSelection(); if (s) s.removeAllRanges(); }, function () {});
  });
  function placeFab(r) {
    fab.classList.remove("hidden");
    var w = fab.offsetWidth || 90, hh = fab.offsetHeight || 24;
    var x = Math.min(Math.max(6, r.right - w), window.innerWidth - w - 6);
    var y = r.top - hh - 4; if (y < 4) y = Math.min(r.bottom + 4, window.innerHeight - hh - 4);
    fab.style.left = x + "px"; fab.style.top = y + "px";
  }
  function selectionFab() {
    var s = window.getSelection();
    if (!s || s.isCollapsed || !s.rangeCount) return false;
    var t = s.toString().trim();
    if (!t || !feed.contains(s.anchorNode) || !feed.contains(s.focusNode)) return false;
    fabText = t; placeFab(s.getRangeAt(0).getBoundingClientRect());
    return true;
  }
  document.addEventListener("mouseup", function () { setTimeout(selectionFab, 0); });
  document.addEventListener("keyup", function (e) { if (e.shiftKey) selectionFab(); });
  feed.addEventListener("mouseover", function (e) {
    var m = e.target.closest && e.target.closest(".msg");
    if (!m || m === hoverEl) return;
    var s = window.getSelection(); if (s && !s.isCollapsed) return;
    var r = rows[m.dataset.rid]; if (!r || !r.item.text) return;
    clearTimeout(hideT); hoverEl = m; fabText = r.item.text;
    var rc = m.getBoundingClientRect(); placeFab({ right: rc.right - 8, top: rc.top + 20, bottom: rc.top + 20 });
  });
  document.addEventListener("mouseover", function (e) {
    if (e.target.closest && (e.target.closest(".msg") || e.target.closest(".council-fab"))) { clearTimeout(hideT); return; }
    clearTimeout(hideT);
    hideT = setTimeout(function () { var s = window.getSelection(); if (!s || s.isCollapsed) { fab.classList.add("hidden"); hoverEl = null; } }, 250);
  });
  feed.addEventListener("scroll", function () { var s = window.getSelection(); if (!s || s.isCollapsed) { fab.classList.add("hidden"); hoverEl = null; } else selectionFab(); });
  document.addEventListener("selectionchange", function () { var s = window.getSelection(); if (!s || s.isCollapsed) { if (!hoverEl) fab.classList.add("hidden"); } });
  start();
})();
