/* MCP server management (settings page, right-panel view "MCP").
 * Bridge: mcp.list -> [Server]; mcp.save {server}; mcp.delete {name}; mcp.candidates -> [{name, agent|source,
 * transport, command, url, imported}]; mcp.import {names}.
 * Server: {name, transport: stdio|http|sse, command, args[], env{}, url, headers{}, enabled, agents[] (empty=all),
 * projects[] (empty=all), source}. Secrets are stored as plain values in the cce settings (no encryption);
 * they are only masked on screen with a reveal toggle. */
(function (w) {
  "use strict";
  var h = w.cce.h, ic = w.cce.icon;
  var servers = [], agents = [], projects = [];
  var listEl = document.getElementById("list");
  var SECRET = /key|token|secret|passw|auth|credential|bearer/i;
  function isSecret(k, v) { return SECRET.test(k || "") || /:\/\/[^\/\s]*:[^@\s]*@/.test(v || ""); }

  function call(m, a) { return w.cce.call(m, a); }
  function agentName(id) { return w.cce.agentName(id, agents); }
  function projName(id) { var p = projects.filter(function (x) { return x.id === id; })[0]; return p ? p.name : id; }

  /* ---------------------------------------------------------------- list */
  function chip(text, title) { return h("span", { class: "chip", title: title || null }, text); }
  function scopeChips(list, all, name) {
    if (!list || !list.length) return [chip(all, "套用到" + all.replace(/^所有/, "所有"))];
    return list.map(function (id) { return chip(name(id)); });
  }
  function row(s) {
    var t = s.transport || "stdio";
    var target = t === "stdio" ? [s.command].concat(s.args || []).join(" ") : s.url;
    var on = s.enabled !== false;
    var sw = h("input", { type: "checkbox", checked: on, "aria-label": "啟用 " + s.name });
    sw.addEventListener("change", function () {
      var next = Object.assign({}, s, { enabled: sw.checked });
      save(next).then(load, function () { sw.checked = !sw.checked; });
    });
    return h("section", { class: "srv" + (on ? "" : " off") },
      h("div", { class: "row" },
        h("label", { class: "switch", title: on ? "已啟用" : "已停用" }, sw),
        h("span", { class: "nm ellipsis", title: s.name }, s.name),
        h("span", { class: "badge t " + t }, t),
        h("span", { class: "grow" }),
        h("span", { class: "acts" },
          h("button", { class: "ib", type: "button", title: "編輯", "aria-label": "編輯 " + s.name, onclick: function () { editDialog(s); } }, ic("pencil")),
          h("button", { class: "ib danger", type: "button", title: "刪除", "aria-label": "刪除 " + s.name, onclick: function () { delDialog(s); } }, ic("trash-2")))),
      h("div", { class: "cmd ellipsis", title: target || "" }, target || "（未設定）"),
      h("div", { class: "meta" },
        scopeChips(s.agents, "所有 agent", agentName), scopeChips(s.projects, "所有專案", projName),
        s.source ? h("span", { title: "來源" }, "· 來源：" + s.source) : null));
  }
  function render() {
    w.cce.clear(listEl);
    document.getElementById("count").textContent = servers.length ? servers.filter(function (s) { return s.enabled !== false; }).length + "/" + servers.length : "";
    if (!servers.length) {
      listEl.appendChild(h("div", { class: "empty" }, "還沒有 MCP 伺服器。", h("br"), "按「新增」建立，或「從現有設定匯入」。"));
      return;
    }
    servers.forEach(function (s) { listEl.appendChild(row(s)); });
  }
  function load() {
    return call("mcp.list").then(function (r) { servers = r || []; render(); }, function (e) {
      w.cce.clear(listEl).appendChild(h("div", { class: "empty" }, "讀取失敗：" + (e && e.message || e)));
    });
  }
  function save(s) {
    /* fields at the top level and also under "server", so either argument shape decodes */
    return w.cce.guard(call("mcp.save", Object.assign({}, s, { server: s })));
  }

  /* ---------------------------------------------------------------- dialogs */
  function modal(title, body, footer, onClose) {
    var ov = h("div", { class: "ov", role: "dialog", "aria-modal": "true", "aria-label": title });
    function close() { ov.remove(); document.removeEventListener("keydown", key, true); if (onClose) onClose(); }
    function key(e) { if (e.key === "Escape") { e.stopPropagation(); close(); } }
    document.addEventListener("keydown", key, true);
    ov.addEventListener("mousedown", function (e) { if (e.target === ov) close(); });
    ov.appendChild(h("div", { class: "dlg" },
      h("header", null, h("strong", { class: "grow" }, title),
        h("button", { class: "ib", type: "button", title: "關閉", "aria-label": "關閉", onclick: close }, ic("x"))),
      h("div", { class: "body" }, body), h("footer", null, footer(close))));
    document.body.appendChild(ov);
    return { close: close, el: ov };
  }

  /* key/value editor; secret-looking values are masked with an eye toggle */
  function kvEditor(obj, keyPh, valPh) {
    var wrap = h("div", { class: "kv2" }), rows = [];
    function addRow(k, v) {
      var ki = h("input", { type: "text", class: "mono-in", placeholder: keyPh, value: k || "", "aria-label": keyPh });
      var vi = h("input", { type: isSecret(k, v) ? "password" : "text", class: "mono-in", placeholder: valPh, value: v || "", "aria-label": valPh, autocomplete: "off" });
      var eye = h("button", { class: "ib", type: "button", title: "顯示 / 隱藏", "aria-label": "顯示或隱藏值" }, ic("eye"));
      var del = h("button", { class: "ib danger", type: "button", title: "移除", "aria-label": "移除此列" }, ic("x"));
      var r = { ki: ki, vi: vi, els: [ki, vi, eye, del] };
      eye.addEventListener("click", function () {
        var hide = vi.type === "text";
        vi.type = hide ? "password" : "text";
        eye.replaceChildren(ic(hide ? "eye" : "eye-off"));
      });
      ki.addEventListener("input", function () { if (SECRET.test(ki.value) && vi.type === "text" && !vi.value) vi.type = "password"; });
      del.addEventListener("click", function () { r.els.forEach(function (e) { e.remove(); }); rows.splice(rows.indexOf(r), 1); });
      rows.push(r); r.els.forEach(function (e) { wrap.appendChild(e); });
      if (vi.type === "password") eye.replaceChildren(ic("eye"));
    }
    Object.keys(obj || {}).forEach(function (k) { addRow(k, obj[k]); });
    return {
      el: h("div", { class: "fld" }, wrap,
        h("div", null, h("button", { class: "btn sm ghost", type: "button", onclick: function () { addRow("", ""); } }, ic("plus"), "新增一列"))),
      value: function () {
        var o = {}; rows.forEach(function (r) { var k = r.ki.value.trim(); if (k) o[k] = r.vi.value; }); return o;
      }
    };
  }

  /* scope picker: 所有 vs 指定; returns the id list (empty = all) */
  function scopePicker(label, allLabel, pickLabel, choices, cur) {
    var name = "sc-" + label, all = h("input", { type: "radio", name: name, checked: !cur.length }), pick = h("input", { type: "radio", name: name, checked: !!cur.length });
    var boxes = choices.map(function (c) { return { id: c.id, el: h("input", { type: "checkbox", checked: cur.indexOf(c.id) >= 0 }), label: c.name }; });
    var sub = h("div", { class: "sub" }, boxes.map(function (b) { return h("label", null, b.el, b.label); }));
    function sync() { sub.classList.toggle("hidden", !pick.checked); }
    all.addEventListener("change", sync); pick.addEventListener("change", sync); sync();
    if (!choices.length) pick.disabled = true;
    return {
      el: h("div", { class: "fld" }, h("span", { class: "lb" }, label),
        h("div", { class: "scope" }, h("label", null, all, allLabel), h("label", null, pick, pickLabel), sub)),
      value: function () { return all.checked ? [] : boxes.filter(function (b) { return b.el.checked; }).map(function (b) { return b.id; }); }
    };
  }

  function editDialog(s0) {
    var isNew = !s0, s = Object.assign({ transport: "stdio", enabled: true, args: [], env: {}, headers: {}, agents: [], projects: [] }, s0 || {});
    var name = h("input", { type: "text", value: s.name || "", placeholder: "例如 filesystem", disabled: !isNew, "aria-label": "名稱" });
    var tr = h("select", { "aria-label": "傳輸" }, ["stdio", "http", "sse"].map(function (t) { return h("option", { value: t, selected: t === s.transport }, t); }));
    var cmd = h("input", { type: "text", class: "mono-in", value: s.command || "", placeholder: "npx", "aria-label": "指令" });
    var args = h("textarea", { class: "mono-in", rows: 3, placeholder: "每行一個參數", "aria-label": "參數" }); args.value = (s.args || []).join("\n");
    var env = kvEditor(s.env, "變數名稱", "值");
    var url = h("input", { type: "text", class: "mono-in", value: s.url || "", placeholder: "https://example.com/mcp", "aria-label": "URL" });
    var hdr = kvEditor(s.headers, "標頭名稱", "值");
    var en = h("input", { type: "checkbox", checked: s.enabled !== false });
    var ag = scopePicker("適用 Agent", "所有 agent", "指定 agent", agents.filter(function (a) { return a.id; }).map(function (a) { return { id: a.id, name: a.name || a.id }; }), s.agents || []);
    var pr = scopePicker("適用專案", "所有專案", "指定專案", projects.map(function (p) { return { id: p.id, name: p.name }; }), s.projects || []);
    var err = h("div", { class: "err-t hidden" });
    var stdioBox = h("div", { class: "col", style: "gap:10px" },
      h("div", { class: "fld" }, h("label", null, "指令"), cmd), h("div", { class: "fld" }, h("label", null, "參數"), args),
      h("div", { class: "fld" }, h("span", { class: "lb" }, "環境變數（敏感值預設遮蔽）"), env.el));
    var httpBox = h("div", { class: "col", style: "gap:10px" },
      h("div", { class: "fld" }, h("label", null, "URL"), url),
      h("div", { class: "fld" }, h("span", { class: "lb" }, "標頭（敏感值預設遮蔽）"), hdr.el));
    function sync() { var st = tr.value === "stdio"; stdioBox.classList.toggle("hidden", !st); httpBox.classList.toggle("hidden", st); }
    tr.addEventListener("change", sync); sync();
    var body = [
      h("div", { class: "fld" }, h("label", null, "名稱"), name),
      h("div", { class: "fld" }, h("label", null, "傳輸"), tr), stdioBox, httpBox, ag.el, pr.el,
      h("label", { class: "switch" }, en, "啟用"),
      h("div", { class: "hint dim", style: "font-size:11px" }, "金鑰以明文存於 cce 設定檔（不加密，與其他設定相同），畫面上僅遮蔽顯示。"),
      err];
    modal(isNew ? "新增 MCP 伺服器" : "編輯 " + s.name, body, function (close) {
      var ok = h("button", { class: "btn primary", type: "button" }, "儲存");
      ok.addEventListener("click", function () {
        var n = name.value.trim(), st = tr.value, msg = "";
        if (!n) msg = "請輸入名稱";
        else if (isNew && servers.some(function (x) { return x.name === n; })) msg = "已有同名伺服器";
        else if (st === "stdio" && !cmd.value.trim()) msg = "請輸入指令";
        else if (st !== "stdio" && !/^https?:\/\//i.test(url.value.trim())) msg = "URL 需以 http:// 或 https:// 開頭";
        if (msg) { err.textContent = msg; err.classList.remove("hidden"); return; }
        var out = Object.assign({}, s0 || {}, { name: n, transport: st, enabled: en.checked, agents: ag.value(), projects: pr.value() });
        if (st === "stdio") {
          out.command = cmd.value.trim();
          out.args = args.value.split("\n").map(function (x) { return x.trim(); }).filter(Boolean);
          out.env = env.value(); out.url = ""; out.headers = {};
        } else {
          out.url = url.value.trim(); out.headers = hdr.value(); out.command = ""; out.args = []; out.env = {};
        }
        if (isNew && !out.source) out.source = "cce";
        ok.disabled = true;
        save(out).then(function () { close(); load(); }, function () { ok.disabled = false; });
      });
      return [h("span", { class: "grow" }), h("button", { class: "btn", type: "button", onclick: close }, "取消"), ok];
    });
    name.focus();
  }

  function delDialog(s) {
    modal("刪除 MCP 伺服器", [h("div", null, "確定要刪除「", h("b", null, s.name), "」嗎？各 agent 之後啟動時將不再載入它。")], function (close) {
      var ok = h("button", { class: "btn danger", type: "button" }, "刪除");
      ok.addEventListener("click", function () {
        ok.disabled = true;
        w.cce.guard(call("mcp.delete", { name: s.name }), "已刪除 " + s.name).then(function () { close(); load(); }, function () { ok.disabled = false; });
      });
      return [h("span", { class: "grow" }), h("button", { class: "btn", type: "button", onclick: close }, "取消"), ok];
    });
  }

  function importDialog() {
    var body = h("div", { class: "col", style: "gap:10px" }, h("div", { class: "dim" }, "讀取中…"));
    var checks = [], okBtn;
    var m = modal("從現有設定匯入", body, function (close) {
      okBtn = h("button", { class: "btn primary", type: "button", disabled: true }, "匯入選取項目");
      okBtn.addEventListener("click", function () {
        var names = checks.filter(function (c) { return c.el.checked; }).map(function (c) { return c.name; });
        if (!names.length) return;
        okBtn.disabled = true;
        w.cce.guard(call("mcp.import", { names: names }), "已匯入 " + names.length + " 個伺服器").then(function () { close(); load(); }, function () { okBtn.disabled = false; });
      });
      return [h("span", { class: "grow" }), h("button", { class: "btn", type: "button", onclick: close }, "取消"), okBtn];
    });
    function refresh() { okBtn.disabled = !checks.some(function (c) { return c.el.checked; }); }
    call("mcp.candidates").then(function (cs) {
      cs = cs || []; w.cce.clear(body);
      if (!cs.length) { body.appendChild(h("div", { class: "empty" }, "在其他 agent 的設定中找不到 MCP 伺服器。")); return; }
      var groups = {}, order = [];
      cs.forEach(function (c) { var g = c.agent || c.source || "其他"; if (!groups[g]) { groups[g] = []; order.push(g); } groups[g].push(c); });
      order.forEach(function (g) {
        var rows = groups[g].map(function (c) {
          var done = !!(c.imported || c.exists || servers.some(function (s) { return s.name === c.name; }));
          var el = h("input", { type: "checkbox", disabled: done, "aria-label": c.name });
          if (!done) checks.push({ el: el, name: c.name });
          el.addEventListener("change", refresh);
          var t = c.transport || "stdio", target = c.url || [c.command].concat(c.args || []).join(" ");
          var r = h("label", { class: "crow" + (done ? " done" : "") }, el, h("b", null, c.name), h("span", { class: "badge t " + t }, t),
            h("span", { class: "cmd ellipsis grow", title: target }, target), done ? h("span", { class: "dim" }, "已匯入") : null);
          return r;
        });
        body.appendChild(h("div", { class: "cgrp" }, h("div", { class: "gh" }, agentName(g)), rows));
      });
    }, function (e) { w.cce.clear(body).appendChild(h("div", { class: "empty" }, "讀取失敗：" + (e && e.message || e))); });
  }

  /* ---------------------------------------------------------------- boot */
  var bi = document.getElementById("btn-import"), ba = document.getElementById("btn-add");
  bi.append(ic("download"), "從現有設定匯入"); ba.append(ic("plus"), "新增");
  bi.addEventListener("click", importDialog);
  ba.addEventListener("click", function () { editDialog(null); });
  w.cce.onEvent(function (ev) { if (ev.kind === "mcp") load(); });
  Promise.all([w.cce.agents(), call("projects.list").catch(function () { return []; })]).then(function (r) {
    agents = r[0] || []; projects = r[1] || []; return load();
  });
})(window);
