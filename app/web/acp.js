/* ACP tab: renders the conversation of an agent that runs over the Agent Client
 * Protocol and provides cc-engine's own terminal-styled input box.
 * Bridge: acp.prompt / acp.cancel / acp.permission / acp.state / acp.complete /
 * acp.mode / acp.model plus output.list and the "cce.event" stream. */
(function () {
  "use strict";
  var h = cce.h;
  function $(id) { return document.getElementById(id); }
  var feed = $("feed"), jump = $("jump"), input = $("input"), pop = $("pop"), composer = $("composer");
  var session = cce.q.get("session") || "";
  var rows = {}, order = [], openTools = {}, pending = {};
  var st = { modes: [], models: [], commands: [], pending: [], queued: 0 };
  var sessionInfo = {}, agents = [];
  var stick = true, unseen = 0, files = {}, turnStart = 0;
  var hist = [], hpos = -1, draft = "";
  var att = cce.attachImages(input, $("thumbs"), {});

  var GLYPH = { read: "◧", edit: "✎", delete: "✕", move: "⇄", grep: "⌕", bash: "▸", think: "◌", fetch: "⇣", mode: "⇆" };
  function glyph(name) { return GLYPH[(name || "").toLowerCase()] || "⎔"; }
  function atBottom() { return feed.scrollHeight - feed.scrollTop - feed.clientHeight < 48; }
  function toBottom() { feed.scrollTop = feed.scrollHeight; }
  function fmtN(n) { return n >= 1e6 ? (n / 1e6).toFixed(1) + "M" : n >= 1e3 ? (n / 1e3).toFixed(1) + "k" : String(n || 0); }
  function errMsg(e) { return (e && e.message) || String(e); }

  /* ---------------------------------------------------------------- rendering */

  function userRow(it) {
    return h("div", { class: "msg user" }, h("div", { class: "body" }, h("span", {}, it.text || "")));
  }
  function assistantRow(it) {
    var b = h("div", { class: "body md", html: md.render(it.text || "") });
    md.hydrate(b);
    return h("div", { class: "msg assistant" }, b);
  }

  function diffBlock(d) {
    var box = h("div", { class: "diff" });
    String(d.patch || "").split("\n").forEach(function (l) {
      var c = l.charAt(0) === "+" ? "a" : l.charAt(0) === "-" ? "r" : "c";
      box.appendChild(h("div", { class: c }, l || " "));
    });
    return box;
  }

  function toolDetail(it, data) {
    var t = it.tool || {}, box = h("div", { class: "tooldetail" });
    var title = data.title || t.summary || "";
    if (title) box.appendChild(h("div", {}, h("span", { class: "kv" }, "標題 "), title));
    (data.locations || []).forEach(function (l) {
      box.appendChild(h("div", {}, h("span", { class: "kv" }, "位置 "), l.path + (l.line ? ":" + l.line : "")));
    });
    (data.diffs || []).forEach(function (d) {
      box.appendChild(h("div", { class: "kv" }, d.path + " · +" + d.added + " −" + d.removed + (d.new ? " (新檔)" : "")));
      if (d.patch) box.appendChild(h("pre", {}, diffBlock(d)));
    });
    if (data.text) box.appendChild(h("pre", {}, data.text));
    if (data.input && !data.text && !(data.diffs || []).length) box.appendChild(h("pre", {}, data.input));
    box.appendChild(h("div", { class: "kv" }, "狀態：" + (data.status || t.status || "")));
    return box;
  }

  function toolRow(it) {
    var t = it.tool || {}, data = cce.parseData(it);
    var running = t.status === "running";
    var row = h("div", { class: "tool " + (t.status || ""), tabindex: "0", role: "button", "aria-expanded": "false", title: t.summary || "" },
      h("span", { class: "g" + (running ? " run" : "") }, glyph(t.name)), h("span", { class: "nm" }, t.name || "tool"),
      h("span", { class: "sm ellipsis" }, t.summary || ""),
      t.status && t.status !== "ok" ? h("span", { class: "dot s-" + (t.status === "error" ? "error" : "running"), title: t.status }) : null,
      h("span", { class: "tm" }, cce.fmtTime(it.time)));
    var detail = null;
    function toggle(force) {
      var open = row.getAttribute("aria-expanded") === "true";
      var want = force === undefined ? !open : force;
      if (want === open) return;
      row.setAttribute("aria-expanded", String(want));
      openTools[it.id] = want;
      if (!want) { if (detail) { detail.remove(); detail = null; } return; }
      detail = toolDetail(it, data);
      row.after(detail);
    }
    row.addEventListener("click", function () { toggle(); });
    row.addEventListener("keydown", function (e) { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); toggle(); } });
    if (openTools[it.id]) setTimeout(function () { if (row.isConnected) toggle(true); }, 0);
    return row;
  }

  function thoughtRow(it) {
    var d = h("details", { class: "thought" }, h("summary", {}, "思考"), h("div", { class: "md", html: md.render(it.text || "") }));
    if (openTools[it.id]) d.open = true;
    d.addEventListener("toggle", function () { openTools[it.id] = d.open; });
    return d;
  }

  function planRow(it) {
    var data = cce.parseData(it), ul = h("ul");
    (data.plan || []).forEach(function (e) { ul.appendChild(h("li", { class: e.status || "pending" }, e.content)); });
    return h("div", { class: "plan" }, h("h4", {}, "計畫"), ul);
  }

  function optLabel(o, i) { return h("span", {}, o.name, " ", h("kbd", {}, String(i + 1))); }

  function permRow(it) {
    var d = cce.parseData(it), settled = d.status !== "pending";
    var card = h("div", { class: "perm" + (settled ? " settled" : ""), tabindex: "-1", "data-req": d.requestId, role: "group", "aria-label": "授權要求" },
      h("div", { class: "ph" }, h("span", { class: "dot s-blocked" }), h("span", { class: "pt" }, d.title || "授權要求"), d.kind ? h("span", { class: "pk" }, d.kind) : null));
    if (d.detail) card.appendChild(h("pre", {}, d.detail));
    if (!settled) {
      var opts = h("div", { class: "opts" });
      (d.options || []).forEach(function (o, i) {
        var cls = o.kind === "allow_once" ? "btn primary" : o.kind.indexOf("reject") === 0 ? "btn danger" : "btn";
        opts.appendChild(h("button", { class: cls, type: "button", onclick: function () { respond(d.requestId, o.optionId); } }, optLabel(o, i)));
      });
      opts.appendChild(h("button", { class: "btn ghost", type: "button", onclick: function () { respond(d.requestId, ""); } }, "略過 ", h("kbd", {}, "Esc")));
      card.appendChild(opts);
      card.appendChild(h("div", { class: "res dim" }, "鍵盤：數字鍵選擇　y 允許一次　a 一律允許　n 拒絕"));
    } else {
      var chosen = (d.options || []).filter(function (o) { return o.optionId === d.chosen; })[0];
      card.appendChild(h("div", { class: "res" }, d.status === "cancelled" ? "已略過" : "已選擇：" + (chosen ? chosen.name : d.chosen)));
    }
    return card;
  }

  function noticeRow(it) {
    var err = it.source === "error";
    return h("div", { class: "anotice" + (err ? " error" : ""), role: "note" },
      h("span", { class: "src" }, err ? "錯誤" : "通知"), h("div", { class: "md", html: md.render(it.text || "") }));
  }

  function build(it) {
    switch (it.kind) {
      case "user": return userRow(it);
      case "assistant": return assistantRow(it);
      case "tool": return toolRow(it);
      case "notice":
        if (it.source === "thought") return thoughtRow(it);
        if (it.source === "plan") return planRow(it);
        if (it.source === "permission") return permRow(it);
        return noticeRow(it);
      case "artifact":
        return h("div", { class: "achip" }, h("button", { type: "button", onclick: function () { cce.openArtifact(it.ref); } },
          h("span", { class: "ic" }, "▣"), h("span", {}, it.text || "成品"), h("span", { class: "dim" }, "在面板開啟")));
    }
    return h("div", { class: "dim" }, it.kind);
  }

  /* Streaming chunks arrive many times per frame: coalesce per animation frame. */
  var queue = {}, queueOrder = [], scheduled = false;
  function enqueue(it, quiet) {
    if (it.session && session && it.session !== session) return;
    if (!queue[it.id]) queueOrder.push(it.id);
    queue[it.id] = it;
    if (quiet) return flush(true);
    if (!scheduled) { scheduled = true; requestAnimationFrame(function () { scheduled = false; flush(false); }); }
  }
  function flush(quiet) {
    var follow = stick, ids = queueOrder, q = queue;
    queue = {}; queueOrder = [];
    var added = 0;
    ids.forEach(function (id) { if (upsert(q[id])) added++; });
    $("scount").textContent = order.length + " 則";
    syncPending();
    if (quiet) return;
    if (follow) { toBottom(); stick = true; }
    else if (added) { unseen += added; jump.textContent = "↓ " + unseen + " 則新訊息"; jump.classList.remove("hidden"); }
  }
  function upsert(it) {
    var old = rows[it.id];
    if (old) {
      var detail = old.el.nextElementSibling && old.el.nextElementSibling.className === "tooldetail" ? old.el.nextElementSibling : null;
      if (detail) detail.remove();
      var el = build(it);
      old.el.replaceWith(el);
      old.el = el; old.item = it;
      return false;
    }
    var empty = feed.querySelector(".empty"); if (empty) empty.remove();
    var el2 = build(it);
    rows[it.id] = { el: el2, item: it };
    order.push(it.id);
    feed.appendChild(el2);
    if (it.kind === "user") { stick = true; toBottom(); }
    return true;
  }

  feed.addEventListener("scroll", function () {
    stick = atBottom();
    if (stick) { unseen = 0; jump.classList.add("hidden"); }
  });
  jump.addEventListener("click", function () { toBottom(); input.focus(); });

  /* ---------------------------------------------------------------- permissions */

  function syncPending() {
    pending = {};
    order.forEach(function (id) {
      var it = rows[id].item;
      if (it.kind === "notice" && it.source === "permission") {
        var d = cce.parseData(it);
        if (d.status === "pending") pending[d.requestId] = d;
      }
    });
  }
  function currentPerm() {
    var ids = Object.keys(pending);
    return ids.length ? pending[ids[ids.length - 1]] : null;
  }
  function respond(requestId, optionId) {
    cce.guard(cce.call("acp.permission", { session: session, requestId: requestId, optionId: optionId })).then(applyState, function () {});
  }
  document.addEventListener("keydown", function (e) {
    var p = currentPerm();
    if (!p || e.ctrlKey || e.metaKey || e.altKey || e.isComposing) return;
    if (document.activeElement === input && input.value) return;
    if (document.querySelector(".menu")) return;
    var opts = p.options || [], pick = null;
    if (/^[1-9]$/.test(e.key)) pick = opts[Number(e.key) - 1];
    else if (e.key === "y") pick = opts.filter(function (o) { return o.kind === "allow_once"; })[0];
    else if (e.key === "a") pick = opts.filter(function (o) { return o.kind === "allow_always"; })[0];
    else if (e.key === "n") pick = opts.filter(function (o) { return o.kind === "reject_once"; })[0] || opts.filter(function (o) { return o.kind === "reject_always"; })[0];
    if (!pick) return;
    e.preventDefault();
    respond(p.requestId, pick.optionId);
  }, true);

  /* ---------------------------------------------------------------- state / header */

  var refreshT = 0;
  function refreshState() {
    clearTimeout(refreshT);
    refreshT = setTimeout(function () { cce.call("acp.state", { session: session }).then(applyState, function () {}); }, 40);
  }
  function applyState(s) {
    if (!s) return;
    var wasTurn = !!st.turn;
    st = s;
    if (st.turn && !wasTurn) turnStart = Date.now();
    var dot = $("sdot"); dot.className = "dot s-" + (s.state || "idle"); dot.title = cce.stateLabel[s.state] || s.state || "";
    var cur = (s.modes || []).filter(function (m) { return m.id === s.mode; })[0];
    var mc = $("modechip");
    if (s.modes && s.modes.length) { mc.textContent = "⏵⏵ " + (cur ? cur.name : s.mode || "模式"); mc.classList.remove("hidden"); } else mc.classList.add("hidden");
    var curM = (s.models || []).filter(function (m) { return m.id === s.model; })[0];
    var mm = $("modelchip");
    if (s.models && s.models.length) { mm.textContent = "◇ " + (curM ? curM.name : s.model || "模型"); mm.classList.remove("hidden"); } else mm.classList.add("hidden");
    var q = $("queued");
    if (s.queued > 0) { q.textContent = "⏎ 已排隊 " + s.queued + " 則"; q.title = (s.queue || []).join("\n"); q.classList.remove("hidden"); } else q.classList.add("hidden");
    paintUsage(s.usage);
    if (s.title) { $("stitle").textContent = s.title; }
    var off = !!s.ended;
    input.disabled = off;
    composer.classList.toggle("off", off);
    input.placeholder = off ? "agent 已結束" : s.turn ? "Enter 排隊　Ctrl+Enter 中斷並送出" : "輸入訊息，@ 提及檔案，/ 使用指令";
    $("hint").innerHTML = s.turn
      ? "<kbd>Enter</kbd> 排隊 · <kbd>Ctrl+Enter</kbd> 中斷送出 · <kbd>Esc</kbd> 中止"
      : "<kbd>Enter</kbd> 送出 · <kbd>Shift+Enter</kbd> 換行 · <kbd>Esc</kbd> 中止";
    paintBusy();
  }
  function paintUsage(u) {
    var el = $("usage");
    if (!u || !u.size) { el.classList.add("hidden"); return; }
    var pct = Math.round(100 * u.used / u.size);
    el.textContent = fmtN(u.used) + " / " + fmtN(u.size) + " · " + pct + "%" + (u.cost ? " · " + (u.currency === "USD" || !u.currency ? "$" : u.currency + " ") + u.cost.toFixed(2) : "");
    el.style.color = pct >= 95 ? "var(--err)" : pct >= 80 ? "var(--warn)" : "";
    el.classList.remove("hidden");
  }
  function header() {
    cce.call("sessions.list").then(function (list) {
      var s = (list || []).filter(function (x) { return x.id === session; })[0];
      if (!s) return;
      sessionInfo = s;
      if (!st.title) $("stitle").textContent = s.title || "對話";
      document.title = "對話 · " + (s.title || "");
      var dot = $("sdot"); dot.className = "dot s-" + s.state; dot.title = cce.stateLabel[s.state] || s.state;
      var meta = $("smeta");
      meta.textContent = cce.agentName(s.agent, agents) + (s.model ? " · " + s.model : ""); meta.classList.remove("hidden");
      var br = $("sbranch");
      if (s.branch) { br.textContent = "⎇ " + s.branch; br.classList.remove("hidden"); } else br.classList.add("hidden");
    }, function () {});
  }

  /* busy line: a braille spinner like the native TUIs */
  var FR = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏", fr = 0;
  function paintBusy() {
    var b = $("busy");
    if (!st.turn && st.state !== "working" && st.state !== "blocked") { b.classList.add("hidden"); return; }
    b.classList.remove("hidden");
    var secs = turnStart ? Math.floor((Date.now() - turnStart) / 1000) : 0;
    $("spin").textContent = FR.charAt(fr++ % FR.length);
    $("busytxt").textContent = (st.state === "blocked" ? "等待你的授權" : "工作中…") + (secs ? "  " + secs + " 秒" : "") + "  · Esc 中止";
  }
  setInterval(function () { if (!$("busy").classList.contains("hidden")) paintBusy(); }, 120);

  $("modechip").addEventListener("click", function () {
    cce.menu($("modechip"), (st.modes || []).map(function (m) {
      return { label: m.name, sub: m.description, cur: m.id === st.mode, onSelect: function () { setMode(m.id); } };
    }));
  });
  $("modelchip").addEventListener("click", function () {
    cce.menu($("modelchip"), (st.models || []).map(function (m) {
      return { label: m.name || m.id, cur: m.id === st.model, onSelect: function () { cce.guard(cce.call("acp.model", { session: session, modelId: m.id })).then(applyState, function () {}); } };
    }));
  });
  function setMode(id) { cce.guard(cce.call("acp.mode", { session: session, modeId: id })).then(applyState, function () {}); }
  function cycleMode() {
    var ms = st.modes || [];
    if (ms.length < 2) return;
    var i = ms.findIndex(function (m) { return m.id === st.mode; });
    setMode(ms[(i + 1) % ms.length].id);
  }

  /* ---------------------------------------------------------------- composer */

  function autosize() {
    input.style.height = "auto";
    input.style.height = Math.min(input.scrollHeight, 264) + "px";
  }
  function mentionFiles(text) {
    return Object.keys(files).filter(function (k) { return text.indexOf(k) >= 0; }).map(function (k) { return files[k]; });
  }
  function send(interrupt) {
    var text = input.value.replace(/\s+$/, ""), imgs = att.paths();
    if (!text && !imgs.length) return;
    if (att.pending()) { cce.toast("圖片儲存中，請稍候…", "warn"); return; }
    if (st.ended) return;
    var fl = mentionFiles(text);
    if (text && hist[hist.length - 1] !== text) { hist.push(text); if (hist.length > 100) hist.shift(); cce.store.set("hist." + session, hist); }
    hpos = -1; draft = "";
    input.value = ""; files = {}; att.clear(); autosize(); closePop();
    stick = true;
    cce.call("acp.prompt", { session: session, text: text, images: imgs, files: fl, interrupt: !!interrupt }).then(applyState, function (e) {
      cce.toast("送出失敗：" + errMsg(e), "err");
      input.value = text; autosize();
    });
  }
  function cancelTurn() {
    cce.call("acp.cancel", { session: session }).then(applyState, function (e) { cce.toast("中止失敗：" + errMsg(e), "err"); });
  }

  /* completion popup: @ files and / commands */
  var popItems = [], popSel = 0, popMode = "", popTok = null, popSeq = 0, popT = 0;
  function closePop() { popItems = []; popMode = ""; pop.classList.add("hidden"); cce.clear(pop); }
  function paintPop() {
    cce.clear(pop);
    if (!popItems.length) { pop.appendChild(h("div", { class: "none" }, popMode === "file" ? "沒有符合的檔案" : "沒有符合的指令")); pop.classList.remove("hidden"); return; }
    popItems.forEach(function (it, i) {
      var row = h("div", { class: "pi" + (i === popSel ? " sel" : ""), role: "option" },
        h("span", { class: "nm" + (it.dir ? " dir" : "") }, popMode === "file" ? it.path : "/" + it.name),
        popMode === "command" ? h("span", { class: "ds" }, (it.description || "") + (it.hint ? "  〈" + it.hint + "〉" : "")) : null);
      row.addEventListener("mousedown", function (e) { e.preventDefault(); pickPop(i); });
      pop.appendChild(row);
    });
    pop.classList.remove("hidden");
    var s = pop.querySelector(".sel"); if (s) s.scrollIntoView({ block: "nearest" });
  }
  function detect() {
    var v = input.value, c = input.selectionStart, before = v.slice(0, c), m;
    if ((m = /(^|\s)@([^\s@]*)$/.exec(before))) return { mode: "file", query: m[2], start: c - m[2].length - 1, end: c };
    if ((m = /^\/([^\s]*)$/.exec(before)) && v.slice(c).indexOf("\n") < 0) return { mode: "command", query: m[1], start: 0, end: c };
    return null;
  }
  function updatePop() {
    var tok = detect();
    if (!tok) return closePop();
    popTok = tok;
    var seq = ++popSeq;
    clearTimeout(popT);
    popT = setTimeout(function () {
      cce.call("acp.complete", { session: session, kind: tok.mode, query: tok.query }).then(function (r) {
        if (seq !== popSeq) return;
        popMode = tok.mode; popItems = r || []; popSel = 0; paintPop();
      }, function () { closePop(); });
    }, tok.mode === "command" ? 0 : 70);
  }
  function pickPop(i) {
    var it = popItems[i], tok = popTok;
    if (!it || !tok) return closePop();
    var v = input.value, rep;
    if (popMode === "file") {
      var name = /\s/.test(it.path) ? '@"' + it.path + '"' : "@" + it.path;
      files[name] = it.abs;
      rep = name + (it.dir ? "" : " ");
    } else rep = "/" + it.name + " ";
    input.value = v.slice(0, tok.start) + rep + v.slice(tok.end);
    var pos = tok.start + rep.length;
    input.setSelectionRange(pos, pos);
    autosize();
    closePop();
    if (popMode === "file" && it.dir) updatePop();
    input.focus();
  }

  input.addEventListener("input", function () { hpos = -1; autosize(); updatePop(); });
  input.addEventListener("click", updatePop);
  input.addEventListener("blur", function () { setTimeout(closePop, 120); });
  input.addEventListener("keydown", function (e) {
    if (e.isComposing || e.keyCode === 229) return; /* IME: Enter confirms the candidate */
    var popOpen = !pop.classList.contains("hidden") && popItems.length;
    if (popOpen) {
      if (e.key === "ArrowDown") { e.preventDefault(); popSel = (popSel + 1) % popItems.length; return paintPop(); }
      if (e.key === "ArrowUp") { e.preventDefault(); popSel = (popSel - 1 + popItems.length) % popItems.length; return paintPop(); }
      if (e.key === "Tab" || (e.key === "Enter" && !e.shiftKey && !e.ctrlKey)) { e.preventDefault(); return pickPop(popSel); }
      if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); return closePop(); }
    }
    if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); send(e.ctrlKey || e.metaKey); return; }
    if (e.key === "Escape") {
      e.preventDefault();
      if (!pop.classList.contains("hidden")) closePop();
      else if (st.turn || st.state === "working" || st.state === "blocked") cancelTurn();
      return;
    }
    if (e.key === "Tab" && e.shiftKey) { e.preventDefault(); cycleMode(); return; }
    if (e.key === "ArrowUp" && !e.shiftKey && input.selectionStart === 0 && input.selectionEnd === 0 && hist.length) {
      e.preventDefault();
      if (hpos < 0) { draft = input.value; hpos = hist.length; }
      if (hpos > 0) { hpos--; input.value = hist[hpos]; autosize(); input.setSelectionRange(0, 0); }
    } else if (e.key === "ArrowDown" && hpos >= 0 && input.selectionStart === input.value.length) {
      e.preventDefault();
      hpos++;
      if (hpos >= hist.length) { hpos = -1; input.value = draft; } else input.value = hist[hpos];
      autosize(); input.setSelectionRange(input.value.length, input.value.length);
    }
  });
  /* Esc anywhere in the page cancels the turn too (the composer is not always focused). */
  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape" || e.defaultPrevented || document.querySelector(".menu")) return;
    if (st.turn || st.state === "working" || st.state === "blocked") { e.preventDefault(); cancelTurn(); }
  });
  composer.addEventListener("mousedown", function (e) {
    if (e.target === composer || e.target.className === "inrow" || e.target.className === "glyph") { e.preventDefault(); input.focus(); }
  });

  /* ---------------------------------------------------------------- start */

  function start() {
    var pre = session ? Promise.resolve() : cce.call("sessions.list").then(function (l) {
      var s = (l || []).filter(function (x) { return x.agent === "opencode" || x.agent === "grok" || x.agent === "agy"; })[0];
      if (s) session = s.id;
    });
    pre.then(function () { return cce.agents(); }).then(function (a) {
      agents = a || [];
      hist = cce.store.get("hist." + session, []);
      header();
      refreshState();
      return session ? cce.call("output.list", { session: session, limit: 500 }) : [];
    }).then(function (items) {
      if (!items || !items.length) feed.appendChild(h("div", { class: "empty" }, "還沒有對話。在下方輸入框開始吧。"));
      (items || []).forEach(function (it) { enqueue(it, true); });
      toBottom(); setTimeout(function () { if (stick) toBottom(); }, 300);
      input.focus();
    }).catch(function (e) { feed.appendChild(h("div", { class: "empty" }, "讀取對話失敗：" + errMsg(e))); });

    cce.onEvent(function (ev) {
      if (ev.session && session && ev.session !== session) return;
      if (ev.kind === "output.item" && ev.data) enqueue(ev.data, false);
      else if (ev.kind === "acp") refreshState();
      else if (ev.kind === "acp.usage" && ev.data) { st.usage = ev.data; paintUsage(ev.data); }
      else if (ev.kind && ev.kind.indexOf("session.") === 0) { header(); refreshState(); }
    });
  }
  window.addEventListener("focus", function () { if (!document.activeElement || document.activeElement === document.body) input.focus(); });
  start();
})();
