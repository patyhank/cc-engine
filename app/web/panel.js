(function () {
  "use strict";
  var h = cce.h;
  cce.views = cce.views || {};
  var q = cce.q, viewParam = q.get("view") || "artifacts";
  var ctx = { project: q.get("project") || "", scope: "project", projects: [], onScope: [] };
  /* Hosted by the native right panel (which owns the tab row): show only the scope controls. */
  if (q.get("view")) document.body.classList.add("embedded");
  var tabsEl = document.getElementById("tabs"), viewEl = document.getElementById("view");
  var scopeSel = document.getElementById("scope"), pname = document.getElementById("pname");
  var mounted = {}, current = "", extFrames = [];

  /* project ids whose items should be shown */
  ctx.projectIds = function () {
    if (ctx.scope === "all" || !ctx.project) return ctx.projects.map(function (p) { return p.id; });
    return [ctx.project];
  };
  ctx.projectName = function (id) {
    var p = ctx.projects.filter(function (x) { return x.id === id; })[0];
    return p ? p.name : id;
  };
  ctx.badge = function (view, n) {
    var b = tabsEl.querySelector('[data-view="' + view + '"] .n');
    if (b) b.textContent = n ? n : "";
  };

  var tabs = [{ id: "artifacts", label: "成品" }, { id: "tasks", label: "任務" }];
  if (viewParam.indexOf("ext:") === 0) tabs.push({ id: viewParam, label: "擴充 " + viewParam.slice(4) });

  /* Extension panels are served by the app under /ext/<extension>/panel/<view>/<entry>;
   * the pages borrow this window's bridge (iframes get none of their own). */
  function mountExt(root, viewId) {
    var fr = h("iframe", { style: "flex:1;border:0;width:100%", title: viewId });
    root.appendChild(fr);
    cce.call("ext.views").then(function (vs) {
      var v = (vs || []).filter(function (x) { return x.panel && x.panel.id === viewId; })[0];
      if (!v) { root.replaceChildren(h("div", { class: "empty" }, "找不到擴充面板 " + viewId)); return; }
      var btn = tabsEl.querySelector('[data-view="ext:' + viewId + '"]');
      if (btn && btn.firstChild) btn.firstChild.textContent = v.panel.title || viewId;
      fr.dataset.base = "ext/" + encodeURIComponent(v.ext) + "/panel/" + encodeURIComponent(viewId) + "/" + v.panel.entry +
        "?project=" + encodeURIComponent(ctx.project) + "&session=" + encodeURIComponent(q.get("session") || "");
      fr.src = fr.dataset.base + "&scope=" + encodeURIComponent(ctx.scope);
      extFrames.push(fr);
    }, function (e) { root.replaceChildren(h("div", { class: "empty" }, "擴充面板載入失敗：" + (e && e.message || e))); });
  }

  function show(id) {
    if (!mounted[id]) {
      var root = h("div", { class: "view hidden", role: "tabpanel" });
      viewEl.appendChild(root);
      mounted[id] = root;
      if (id.indexOf("ext:") === 0) mountExt(root, id.slice(4));
      else cce.views[id].mount(root, ctx);
    }
    Object.keys(mounted).forEach(function (k) { mounted[k].classList.toggle("hidden", k !== id); });
    Array.prototype.forEach.call(tabsEl.children, function (b) { b.setAttribute("aria-selected", String(b.dataset.view === id)); b.tabIndex = b.dataset.view === id ? 0 : -1; });
    current = id;
    if (id.indexOf("ext:") !== 0 && cce.views[id].onShow) cce.views[id].onShow();
  }
  tabs.forEach(function (t) {
    tabsEl.appendChild(h("button", { class: "tab", role: "tab", "data-view": t.id, type: "button", onclick: function () { show(t.id); } },
      t.label, h("span", { class: "n" })));
  });
  tabsEl.addEventListener("keydown", function (e) {
    var i = tabs.findIndex(function (t) { return t.id === current; });
    if (e.key === "ArrowRight") show(tabs[(i + 1) % tabs.length].id);
    else if (e.key === "ArrowLeft") show(tabs[(i + tabs.length - 1) % tabs.length].id);
    else return;
    e.preventDefault(); tabsEl.querySelector('[aria-selected="true"]').focus();
  });

  scopeSel.addEventListener("change", function () {
    ctx.scope = scopeSel.value;
    Object.keys(cce.views).forEach(function (k) { cce.views[k].rescope && mounted[k] && cce.views[k].rescope(); });
    /* extension pages read the scope from their URL: reload them with the new one */
    extFrames.forEach(function (fr) { fr.src = fr.dataset.base + "&scope=" + encodeURIComponent(ctx.scope); });
  });

  cce.call("projects.list").then(function (ps) {
    ctx.projects = ps || [];
    if (!ctx.project && viewParam.indexOf("ext:") !== 0 && ctx.projects.length && cce.mock) ctx.project = ctx.projects[0].id;
    if (ctx.project) {
      pname.textContent = ctx.projectName(ctx.project); pname.classList.remove("hidden");
      var p = ctx.projects.filter(function (x) { return x.id === ctx.project; })[0];
      if (p) pname.title = p.folders.map(function (f) { return f.path; }).join("\n");
    } else { scopeSel.classList.add("hidden"); ctx.scope = "all"; }
  }, function () { ctx.scope = "all"; scopeSel.classList.add("hidden"); }).then(function () {
    var first = tabs.some(function (t) { return t.id === viewParam; }) ? viewParam : "artifacts";
    /* mount the other view too so its tab badge is right */
    ["artifacts", "tasks"].forEach(function (id) { if (id !== first) show(id); });
    show(first);
  });

  cce.onEvent(function (ev) {
    Object.keys(cce.views).forEach(function (k) { if (mounted[k] && cce.views[k].onEvent) cce.views[k].onEvent(ev); });
  });
})();
