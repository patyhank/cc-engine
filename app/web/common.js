/* cce: shared helpers for every page (bridge calls, events, DOM, menus,
 * target picker, image paste). Requires mock.js to have run first so that
 * window.mygo exists, and md.js. */
(function (w) {
  "use strict";
  var cce = (w.cce = {});
  cce.q = new URLSearchParams(location.search);
  cce.mock = !!(w.mygo && w.mygo.__mock);

  function norm(r) {
    if (typeof r === "string" && /^\s*[\[{]/.test(r)) { try { return JSON.parse(r); } catch (e) {} }
    return r;
  }
  cce.call = function (method, args) {
    /* MyGo binds one Go method, "cce.Call"(method, args), because Bind cannot spell dotted names. */
    return Promise.resolve(w.mygo.call("cce.Call", method, args || {})).then(norm);
  };
  /* Go sends model.Event as JSON on "cce.event"; data may be a nested object. */
  cce.onEvent = function (fn) {
    w.mygo.on("cce.event", function (p) {
      var ev = norm(p);
      if (!ev) return;
      if (typeof ev.data === "string") ev.data = norm(ev.data);
      try { fn(ev); } catch (e) { console.error(e); }
    });
  };

  /* ---------------------------------------------------------------- DOM */
  cce.h = function (tag, attrs) {
    var e = document.createElement(tag);
    if (attrs) Object.keys(attrs).forEach(function (k) {
      var v = attrs[k];
      if (v == null || v === false) return;
      if (k === "class") e.className = v;
      else if (k === "style") e.style.cssText = v;
      else if (k === "html") e.innerHTML = v;
      else if (k.indexOf("on") === 0) e.addEventListener(k.slice(2), v);
      else if (k === "for") e.htmlFor = v;
      else if (k === "value" || k === "checked" || k === "disabled" || k === "textContent") e[k] = v;
      else e.setAttribute(k, v === true ? "" : v);
    });
    for (var i = 2; i < arguments.length; i++) add(e, arguments[i]);
    return e;
  };
  function add(e, c) {
    if (c == null || c === false) return;
    if (Array.isArray(c)) c.forEach(function (x) { add(e, x); });
    else e.appendChild(c.nodeType ? c : document.createTextNode(String(c)));
  }
  /* Line icon (Lucide, icons.js) as an inline SVG sized by .ico; decorative unless labelled. */
  cce.icon = function (name, label) {
    var body = (w.CCE_ICONS || {})[name] || "";
    var s = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    s.setAttribute("viewBox", "0 0 24 24"); s.setAttribute("class", "ico");
    if (label) { s.setAttribute("role", "img"); s.setAttribute("aria-label", label); } else s.setAttribute("aria-hidden", "true");
    s.innerHTML = body;
    return s;
  };
  /* Zoom chords never reach the native window while a WebView has focus: forward them. */
  document.addEventListener("keydown", function (e) {
    if (!e.ctrlKey || e.metaKey) return;
    var d = null, k = e.key, c = e.code;
    if (k === "=" || k === "+" || c === "NumpadAdd" || c === "Equal") d = 1;
    else if (k === "-" || k === "_" || c === "NumpadSubtract" || c === "Minus") d = -1;
    else if ((k === "0" || c === "Numpad0" || c === "Digit0") && !e.shiftKey) d = 0;
    if (d === null) return;
    e.preventDefault();
    try { Promise.resolve(cce.call("ui.zoom", { dir: d })).catch(function () {}); } catch (x) {}
  }, true);
  cce.clear = function (e) { while (e.firstChild) e.removeChild(e.firstChild); return e; };
  cce.esc = function (s) { return w.md.esc(s); };
  cce.toast = function (text, level) {
    var t = cce.h("div", { class: "toast " + (level || ""), role: "status" }, text);
    document.body.appendChild(t);
    setTimeout(function () { t.remove(); }, 3500);
  };
  cce.guard = function (p, okMsg) {
    return Promise.resolve(p).then(function (r) { if (okMsg) cce.toast(okMsg); return r; },
      function (e) { cce.toast("失敗：" + (e && e.message || e), "err"); throw e; });
  };
  cce.pad = function (n) { return n < 10 ? "0" + n : "" + n; };
  cce.fmtTime = function (t) { var d = new Date(t); return isNaN(d) ? "" : cce.pad(d.getHours()) + ":" + cce.pad(d.getMinutes()); };
  cce.ago = function (t) {
    var s = Math.max(0, (Date.now() - new Date(t).getTime()) / 1000);
    if (isNaN(s)) return "";
    if (s < 60) return "剛剛";
    if (s < 3600) return Math.floor(s / 60) + " 分鐘前";
    if (s < 86400) return Math.floor(s / 3600) + " 小時前";
    return Math.floor(s / 86400) + " 天前";
  };
  cce.store = {
    get: function (k, d) { try { var v = localStorage.getItem("cce." + k); return v == null ? d : JSON.parse(v); } catch (e) { return d; } },
    set: function (k, v) { try { localStorage.setItem("cce." + k, JSON.stringify(v)); } catch (e) {} }
  };
  cce.stateLabel = {
    proposed: "待確認", queued: "排隊中", running: "進行中", blocked: "等你處理", done: "完成", failed: "失敗", cancelled: "已取消",
    idle: "閒置", working: "工作中", error: "錯誤"
  };
  cce.agentName = function (id, agents) {
    var a = (agents || []).filter(function (x) { return x.id === id; })[0];
    return a ? a.name : id;
  };

  /* ---------------------------------------------------------------- data helpers */
  var agentsP;
  cce.agents = function () {
    if (!agentsP) agentsP = cce.call("agents.list").then(function (r) { return r || []; }, function () { agentsP = null; return []; });
    return agentsP;
  };
  /* Artifact version files arrive as base64 (Go []byte). */
  cce.b64bytes = function (b64) {
    var bin = atob(b64), out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  };
  cce.b64text = function (b64) { return new TextDecoder().decode(cce.b64bytes(b64 || "")); };
  cce.textB64 = function (s) {
    var bytes = new TextEncoder().encode(s), bin = "";
    for (var i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
    return btoa(bin);
  };
  cce.sniffImage = function (b64) {
    var h = (b64 || "").slice(0, 8);
    if (h.indexOf("iVBOR") === 0) return "image/png";
    if (h.indexOf("/9j/") === 0) return "image/jpeg";
    if (h.indexOf("R0lG") === 0) return "image/gif";
    if (h.indexOf("UklG") === 0) return "image/webp";
    if (/<svg/i.test(cce.b64text(b64).slice(0, 400))) return "image/svg+xml";
    return "application/octet-stream";
  };
  cce.dataURL = function (b64) { return "data:" + cce.sniffImage(b64) + ";base64," + b64; };
  cce.parseData = function (item) {
    var d = item && item.data;
    if (typeof d === "string") { try { d = JSON.parse(d); } catch (e) { d = null; } }
    return d || {};
  };

  /* ---------------------------------------------------------------- menu */
  var openMenu;
  cce.closeMenu = function () { if (openMenu) openMenu(); };
  /* items: {label, sub, cur, header, sep, disabled, onSelect} */
  cce.menu = function (anchor, items, opts) {
    cce.closeMenu();
    opts = opts || {};
    var m = cce.h("div", { class: "menu", role: "menu", tabindex: "-1" });
    var rows = [], sel = -1;
    items.forEach(function (it) {
      if (it.sep) return m.appendChild(cce.h("hr"));
      if (it.header) return m.appendChild(cce.h("div", { class: "mh" }, it.header));
      var r = cce.h("div", { class: "mi" + (it.cur ? " cur" : ""), role: "menuitem" },
        cce.h("span", { class: "grow ellipsis" }, it.label), it.sub ? cce.h("span", { class: "dim" }, it.sub) : null);
      if (it.disabled) r.style.opacity = ".5";
      else r.addEventListener("click", function () { close(); it.onSelect && it.onSelect(); });
      r._ok = !it.disabled;
      rows.push(r); m.appendChild(r);
    });
    document.body.appendChild(m);
    var b = anchor.getBoundingClientRect(), mh = m.offsetHeight, mw = m.offsetWidth;
    var top = b.bottom + 2; if (top + mh > innerHeight - 4) top = Math.max(4, b.top - mh - 2);
    var left = Math.min(b.left, innerWidth - mw - 4);
    if (opts.alignRight) left = Math.max(4, b.right - mw);
    m.style.top = top + "px"; m.style.left = Math.max(4, left) + "px";
    function mark(i) {
      rows.forEach(function (r, k) { r.classList.toggle("sel", k === i); });
      sel = i; if (rows[i]) rows[i].scrollIntoView({ block: "nearest" });
    }
    function step(d) {
      if (!rows.length) return;
      var i = sel;
      for (var n = 0; n < rows.length; n++) { i = (i + d + rows.length) % rows.length; if (rows[i]._ok) break; }
      mark(i);
    }
    function onKey(e) {
      if (e.key === "ArrowDown") { e.preventDefault(); step(1); }
      else if (e.key === "ArrowUp") { e.preventDefault(); step(-1); }
      else if (e.key === "Enter" || e.key === " ") { e.preventDefault(); if (rows[sel]) rows[sel].click(); }
      else if (e.key === "Escape" || e.key === "Tab") { e.preventDefault(); close(); }
    }
    function onDown(e) { if (!m.contains(e.target)) close(); }
    function close() {
      if (!m.parentNode) return;
      m.remove(); openMenu = null;
      document.removeEventListener("mousedown", onDown, true);
      document.removeEventListener("keydown", onKey, true);
      try { anchor.focus(); } catch (e) {}
    }
    document.addEventListener("mousedown", onDown, true);
    document.addEventListener("keydown", onKey, true);
    var cur = rows.findIndex(function (r) { return r.classList.contains("cur"); });
    mark(cur >= 0 ? cur : 0);
    openMenu = close;
    return close;
  };

  /* ---------------------------------------------------------------- target picker */
  /* Split button: main action uses the remembered target, the caret (Alt+Down)
   * chooses agent + model, or an existing session. Without onMain it is a plain
   * chooser button. Each action remembers its own last choice (opts.key). */
  cce.targetPicker = function (opts) {
    var target = opts.initial || cce.store.get("target." + opts.key, null) || { agent: "claude", model: "" };
    var agents = [], sessions = [], mlist = {};
    function modelsOf(a) { return mlist[a.id] || (a.models || []).map(function (m) { return { id: m, label: m }; }); }
    function modelLabel(agent, id) {
      var l = mlist[agent] || [], hit = l.filter(function (m) { return m.id === id; })[0];
      if (hit) return hit.label;
      if (!id) { var d = l.filter(function (m) { return m["default"]; })[0]; return d ? "預設（" + d.label + "）" : "預設"; }
      return id;
    }
    function label() {
      if (target.session) {
        var s = sessions.filter(function (x) { return x.id === target.session; })[0];
        return "分頁 · " + (s ? s.title : target.session);
      }
      return cce.agentName(target.agent, agents) + " · " + modelLabel(target.agent, target.model || "");
    }
    var main = opts.onMain ? cce.h("button", { class: "btn" + (opts.primary ? " primary" : ""), type: "button", onclick: function () { opts.onMain(target); } }) : null;
    var caret = cce.h("button", { class: "btn" + (opts.primary ? " primary" : ""), type: "button", "aria-haspopup": "menu", title: "選擇送出對象 (Alt+↓)", onclick: openIt });
    var wrap = main ? cce.h("span", { class: "split" }, main, caret) : caret;
    function paint() {
      var l = label();
      if (main) { main.textContent = (opts.mainLabel ? opts.mainLabel(target) : "送出") + " · " + l; caret.textContent = "▾"; }
      else caret.textContent = l + " ▾";
    }
    function set(t, quiet) {
      target = t; paint();
      cce.store.set("target." + opts.key, t);
      if (!quiet && opts.onChange) opts.onChange(t);
    }
    function openIt() {
      var items = [];
      agents.forEach(function (a) {
        if (!a.installed) return;
        items.push({ header: a.name + (a.version ? " " + a.version : "") + (a.loggedIn === "no" ? " · 未登入" : a.loggedIn === "expiring" ? " · 登入即將過期" : "") });
        var ml = modelsOf(a), dm = ml.filter(function (m) { return m["default"]; })[0];
        [{ id: "", label: dm ? "預設（" + dm.label + "）" : "預設模型", detail: dm ? dm.detail : "" }].concat(ml).forEach(function (m) {
          var mo = m.id;
          items.push({ label: m.label, sub: m.detail && m.detail !== m.label ? m.detail : "", cur: !target.session && target.agent === a.id && (target.model || "") === mo,
            onSelect: function () { set({ agent: a.id, model: mo }); } });
        });
      });
      if (opts.sessions && sessions.length) {
        items.push({ sep: true }, { header: "送到現有分頁" });
        sessions.forEach(function (s) {
          items.push({ label: s.title, sub: cce.agentName(s.agent, agents), cur: target.session === s.id,
            onSelect: function () { set({ agent: s.agent, model: s.model || "", session: s.id }); } });
        });
      }
      if (!items.length) items.push({ header: "沒有可用的 agent" });
      cce.menu(caret, items, { alignRight: true });
    }
    var keyEl = wrap;
    keyEl.addEventListener("keydown", function (e) { if (e.altKey && e.key === "ArrowDown") { e.preventDefault(); openIt(); } });
    cce.agents().then(function (a) {
      agents = a;
      return Promise.all(a.filter(function (x) { return x.installed; }).map(function (x) {
        return cce.call("agents.models", { agent: x.id }).then(function (l) { mlist[x.id] = l || []; }).catch(function () {});
      }));
    }).then(function () { paint(); return opts.sessions ? cce.call("sessions.list").catch(function () { return []; }) : []; })
      .then(function (s) {
        sessions = (s || []).filter(function (x) { return !opts.project || !x.project || x.project === opts.project; });
        paint();
      });
    paint();
    return { el: wrap, get: function () { return target; }, set: set, refresh: paint, open: openIt,
      setDisabled: function (d) { (main || caret).disabled = !!d; } };
  };

  /* ---------------------------------------------------------------- images */
  /* Paste or drop images into a textarea; each is saved through
   * attachments.save and shown as a thumbnail. */
  cce.attachImages = function (ta, thumbsEl, opts) {
    opts = opts || {};
    var list = [];
    function render() {
      cce.clear(thumbsEl);
      list.forEach(function (it) {
        var b = cce.h("button", { type: "button", title: "移除", "aria-label": "移除圖片", onclick: function () {
          list.splice(list.indexOf(it), 1); render(); opts.onChange && opts.onChange();
        } }, "×");
        var t = cce.h("div", { class: "thumb" + (it.path ? "" : " busy"), title: it.path || "儲存中…", style: "background-image:url(" + it.url + ")" }, b);
        thumbsEl.appendChild(t);
      });
    }
    function addFile(file) {
      var fr = new FileReader();
      fr.onload = function () {
        var it = { url: fr.result, path: "" };
        list.push(it); render(); opts.onChange && opts.onChange();
        cce.call("attachments.save", { dataURL: fr.result }).then(function (r) {
          it.path = (r && r.path) || ""; render(); opts.onChange && opts.onChange();
        }, function (e) {
          list.splice(list.indexOf(it), 1); render(); cce.toast("圖片儲存失敗：" + (e && e.message || e), "err");
        });
      };
      fr.readAsDataURL(file);
    }
    ta.addEventListener("paste", function (e) {
      var files = [];
      Array.prototype.forEach.call((e.clipboardData && e.clipboardData.items) || [], function (i) {
        if (i.kind === "file" && /^image\//.test(i.type)) files.push(i.getAsFile());
      });
      if (files.length) { e.preventDefault(); files.forEach(addFile); }
    });
    ta.addEventListener("dragover", function (e) { e.preventDefault(); });
    ta.addEventListener("drop", function (e) {
      var fs = Array.prototype.filter.call((e.dataTransfer && e.dataTransfer.files) || [], function (f) { return /^image\//.test(f.type); });
      if (fs.length) { e.preventDefault(); fs.forEach(addFile); }
    });
    return {
      paths: function () { return list.filter(function (x) { return x.path; }).map(function (x) { return x.path; }); },
      pending: function () { return list.some(function (x) { return !x.path; }); },
      clear: function () { list = []; render(); },
      add: addFile
    };
  };

  /* ---------------------------------------------------------------- misc */
  cce.focusSession = function (id) { return cce.call("ui.focusSession", { id: id }).catch(function () {}); };
  cce.openArtifact = function (id) { return cce.call("ui.openArtifact", { id: id }).catch(function () {}); };
  cce.ctrlEnter = function (el, fn) {
    el.addEventListener("keydown", function (e) { if (e.key === "Enter" && (e.ctrlKey || e.metaKey) && !e.shiftKey) { e.preventDefault(); fn(); } });
  };
})(window);
