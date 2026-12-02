(function () {
  "use strict";
  var h = cce.h;
  cce.views = cce.views || {};
  var TERMINAL = { done: 1, failed: 1, cancelled: 1 };

  cce.views.tasks = {
    mount: function (root, ctx) {
      var tasks = {}, sel = "", collapsed = {}, folded = {}, agents = [];
      var listEl = h("div", { class: "tlist", role: "tree", "aria-label": "任務樹", tabindex: "0" });
      var detail = h("div", { class: "tdetail" });
      root.append(listEl, detail);
      var imgs = null;

      function load() {
        var ids = ctx.projectIds();
        return Promise.all([cce.agents(), Promise.all((ids.length ? ids : [""]).map(function (p) {
          return cce.call("tasks.list", p ? { project: p } : {}).catch(function () { return []; });
        }))]).then(function (r) {
          agents = r[0] || []; tasks = {};
          r[1].forEach(function (l) { (l || []).forEach(function (t) { tasks[t.id] = t; }); });
          paint();
          if (!sel || !tasks[sel]) { var first = Object.keys(tasks).map(function (k) { return tasks[k]; }).sort(byNew)[0]; sel = first ? first.id : ""; }
          paint(); paintDetail();
        });
      }
      function byNew(a, b) { return new Date(b.created) - new Date(a.created); }
      function byOld(a, b) { return new Date(a.created) - new Date(b.created); }
      function active() { return Object.keys(tasks).filter(function (k) { return !TERMINAL[tasks[k].state]; }).length; }

      /* ---------- tree */
      function children(id, pid) {
        return Object.keys(tasks).map(function (k) { return tasks[k]; })
          .filter(function (t) { return t.project === pid && (t.parent || "") === id; }).sort(byOld);
      }
      function roots(pid) {
        return Object.keys(tasks).map(function (k) { return tasks[k]; })
          .filter(function (t) { return t.project === pid && (!t.parent || !tasks[t.parent]); }).sort(byOld);
      }
      var visible = [];
      function paint() {
        cce.clear(listEl); visible = [];
        ctx.badge("tasks", active());
        var ids = ctx.projectIds(), any = false;
        ids.forEach(function (pid) {
          var rs = roots(pid);
          if (!rs.length && ids.length > 1) return;
          any = any || rs.length > 0;
          var p = ctx.projects.filter(function (x) { return x.id === pid; })[0];
          if (ids.length > 1 || (p && p.folders && p.folders.length > 1)) {
            listEl.appendChild(h("div", { class: "phead", role: "presentation", onclick: function () { folded[pid] = !folded[pid]; paint(); } },
              h("span", { class: "car" }, folded[pid] ? "▸" : "▾"), h("span", {}, p ? p.name : pid),
              p ? h("span", { class: "chip f", title: p.folders.map(function (f) { return f.path; }).join("\n") }, p.folders.length + " 個資料夾") : null));
          }
          if (folded[pid]) return;
          rs.forEach(function (t) { row(t, 0); });
        });
        if (!any) listEl.appendChild(h("div", { class: "empty" }, "目前沒有任務。agent 呼叫 delegate 後，交接卡片確認的任務會出現在這裡。"));
      }
      function row(t, depth) {
        var kids = children(t.id, t.project), open = !collapsed[t.id];
        var queued = (t.supplements || []).filter(function (s) { return !s.sent; }).length;
        var r = h("div", { class: "trow", role: "treeitem", tabindex: "-1", "aria-level": depth + 1, "aria-selected": String(sel === t.id), "data-id": t.id,
          style: "padding-left:" + (8 + depth * 16) + "px", onclick: function () { select(t.id); } },
          h("span", { class: "car", onclick: kids.length ? function (e) { e.stopPropagation(); collapsed[t.id] = open; paint(); } : null }, kids.length ? (open ? "▾" : "▸") : ""),
          h("span", { class: "dot s-" + t.state, title: cce.stateLabel[t.state] || t.state }),
          h("span", { class: "tt ellipsis", title: t.title }, t.title),
          queued ? h("span", { class: "q", title: "排隊中的補充" }, "✎" + queued) : null,
          h("span", { class: "ag" }, t.agent + (t.worktree ? " ⎇" : "")),
          h("span", { class: "dim", style: "font-size:11px;flex:none" }, cce.ago(t.updated)));
        if (kids.length) r.setAttribute("aria-expanded", String(open));
        listEl.appendChild(r); visible.push(t.id);
        if (open) kids.forEach(function (k) { row(k, depth + 1); });
      }
      listEl.addEventListener("keydown", function (e) {
        var i = visible.indexOf(sel), t = tasks[sel];
        if (e.key === "ArrowDown") { select(visible[Math.min(visible.length - 1, i + 1)]); }
        else if (e.key === "ArrowUp") { select(visible[Math.max(0, i - 1)]); }
        else if (e.key === "ArrowRight" && t && collapsed[t.id]) { collapsed[t.id] = false; paint(); }
        else if (e.key === "ArrowLeft" && t && !collapsed[t.id] && children(t.id, t.project).length) { collapsed[t.id] = true; paint(); }
        else return;
        e.preventDefault();
      });
      function select(id) {
        if (!id) return;
        sel = id; paint(); paintDetail();
        var r = listEl.querySelector('[data-id="' + id + '"]'); if (r) r.scrollIntoView({ block: "nearest" });
      }

      /* ---------- detail */
      function kv(k, v) { return v ? [h("span", { class: "k" }, k), h("span", {}, v)] : null; }
      function paintDetail() {
        var keepText = detail.querySelector("textarea") ? detail.querySelector("textarea").value : "";
        cce.clear(detail); imgs = null;
        var t = tasks[sel];
        if (!t) { detail.appendChild(h("div", { class: "empty" }, "選一個任務")); return; }
        var p = t.handoff || {};
        detail.appendChild(h("div", { class: "row" },
          h("h3", { class: "grow ellipsis", title: t.title }, t.title), h("span", { class: "badge s-" + t.state }, cce.stateLabel[t.state] || t.state)));
        detail.appendChild(h("div", { style: "white-space:pre-wrap" }, t.goal || ""));
        detail.appendChild(h("div", { class: "kv" }, [
          kv("完成條件", t.doneWhen),
          kv("agent", cce.agentName(t.agent, agents) + (t.model ? " · " + t.model : "") + " · " + (t.mode === "headless" ? "背景執行" : "互動分頁")),
          kv("專案", ctx.projectName(t.project) + (t.folder ? " / " + t.folder.split(/[\\/]/).pop() : "")),
          kv("worktree", t.worktree ? "⎇ " + t.worktree : ""),
          kv("更新", cce.ago(t.updated))
        ]));
        var chips = h("div", { class: "chips" });
        if (p.summary) chips.appendChild(h("span", { class: "chip", title: p.summary }, cce.icon("file-text"), "摘要"));
        (p.files || []).forEach(function (f) { chips.appendChild(h("span", { class: "chip mono", title: f.path }, cce.icon("file"), f.path.split(/[\\/]/).slice(-2).join("/"))); });
        (p.logs || []).length && chips.appendChild(h("span", { class: "chip" }, cce.icon("list-tree"), "紀錄 " + p.logs.length));
        (p.artifacts || []).forEach(function (id) { chips.appendChild(h("button", { class: "chip", type: "button", onclick: function () { cce.openArtifact(id); } }, cce.icon("box"), id)); });
        if (chips.childNodes.length) detail.appendChild(chips);
        if (t.result) detail.append(h("div", { class: "sec" }, "結果"), h("div", { class: "md", html: md.render(t.result) }));

        (t.permissions || []).forEach(function (pm) {
          detail.appendChild(h("div", { class: "sup q", role: "group", "aria-label": "權限請求" },
            h("div", { class: "top" }, h("span", { class: "badge s-blocked" }, "需要權限"), h("span", {}, pm.kind || "")),
            h("div", { class: "tx" }, pm.title),
            pm.detail ? h("pre", { class: "mono", style: "white-space:pre-wrap;margin:4px 0" }, pm.detail) : null,
            h("div", { class: "row" }, (pm.options || []).map(function (o) {
              var allow = (o.kind || "").indexOf("allow") === 0;
              return h("button", { class: "btn" + (allow ? "" : " danger"), type: "button", onclick: function () {
                cce.guard(cce.call("tasks.permission", { id: t.id, requestId: pm.id, optionId: o.optionId }), "已回覆").then(refreshOne);
              } }, o.name);
            }))));
        });
        var acts = h("div", { class: "row" });
        if (t.session) acts.appendChild(h("button", { class: "btn", type: "button", onclick: function () { cce.focusSession(t.session); } }, cce.icon("terminal"), "前往分頁"));
        if (t.state === "proposed") acts.appendChild(h("span", { class: "dim" }, "尚未送出：請在輸出區的交接卡片確認"));
        if (!TERMINAL[t.state]) acts.appendChild(h("button", { class: "btn danger", type: "button", onclick: function () {
          cce.guard(cce.call("tasks.cancel", { id: t.id }), "已取消任務").then(refreshOne);
        } }, "取消任務"));
        if (acts.childNodes.length) detail.appendChild(acts);

        var sups = t.supplements || [];
        detail.appendChild(h("div", { class: "sec" }, "補充指示 · " + sups.length));
        if (!sups.length) detail.appendChild(h("div", { class: "dim" }, "沒有補充。預設排入佇列，等 agent 閒置才送出；也可以立即插話。"));
        sups.forEach(function (s) {
          detail.appendChild(h("div", { class: "sup" + (s.sent ? "" : " q") },
            h("div", { class: "top" }, h("span", { class: "badge s-" + (s.sent ? "done" : "blocked") }, s.sent ? "已送出" : "排隊中"),
              s.interrupt ? h("span", { class: "badge s-running" }, "插話") : null, h("span", {}, cce.ago(s.created))),
            h("div", { class: "tx" }, s.text),
            (s.images || []).length ? h("div", { class: "chips" }, s.images.map(function (i) { return h("span", { class: "chip mono", title: i }, "▨ " + i.split(/[\\/]/).pop()); })) : null));
        });

        var ended = !!TERMINAL[t.state];
        var ta = h("textarea", { rows: 2, placeholder: ended ? "任務已結束" : "追加指示…（可貼上圖片）", "aria-label": "追加指示", disabled: ended, value: keepText });
        var thumbs = h("div", { class: "thumbs" });
        imgs = cce.attachImages(ta, thumbs);
        function send(interrupt) {
          var text = ta.value.trim();
          if (!text) return cce.toast("請先寫下指示", "warn");
          if (imgs.pending()) return cce.toast("圖片還在儲存，稍等一下", "warn");
          cce.guard(cce.call("tasks.supplement", { id: t.id, text: text, images: imgs.paths(), interrupt: interrupt }),
            interrupt ? "已插話" : "已排入佇列，agent 閒置時送出").then(function () { keepText = ""; ta.value = ""; imgs.clear(); refreshOne(); });
        }
        cce.ctrlEnter(ta, function () { send(false); });
        ta.addEventListener("keydown", function (e) { if (e.key === "Enter" && e.ctrlKey && e.shiftKey) { e.preventDefault(); send(true); } });
        detail.append(ta, thumbs, h("div", { class: "row" }, h("span", { class: "grow dim" }, h("kbd", {}, "Ctrl+Enter"), " 排入佇列  ", h("kbd", {}, "Ctrl+Shift+Enter"), " 插話"),
          h("button", { class: "btn", type: "button", disabled: ended, onclick: function () { send(false); } }, cce.icon("clock"), "排入佇列"),
          h("button", { class: "btn warn", type: "button", disabled: ended, title: "中斷 agent 並立刻送出", onclick: function () { send(true); } }, cce.icon("zap"), "立即插話")));
      }
      function refreshOne() {
        return cce.call("tasks.get", { id: sel }).then(function (t) { tasks[t.id] = t; paint(); paintDetail(); });
      }

      cce.views.tasks.onEvent = function (ev) {
        if (ev.kind !== "task" || !ev.data || !ev.data.id) return;
        var t = ev.data, inScope = ctx.projectIds().indexOf(t.project) >= 0;
        if (!inScope && !tasks[t.id]) return;
        tasks[t.id] = t;
        var hadFocus = detail.contains(document.activeElement) && document.activeElement.tagName === "TEXTAREA";
        paint();
        if (sel === t.id && !hadFocus) paintDetail();
        else if (sel === t.id && hadFocus) { /* keep the draft; refresh list only */ }
      };
      cce.views.tasks.rescope = load;
      load();
    }
  };
})();
