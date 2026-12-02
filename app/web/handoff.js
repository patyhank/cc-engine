/* Handoff card (OutHandoff): agent-initiated delegation proposal.
 * item.ref = task id. item.data (optional JSON) may carry:
 *   problem          detected-problem line
 *   autoSendSeconds  countdown length;  deadline  RFC3339 when it fires
 *   isolate, branch  worktree toggle default and branch name to show */
(function (w) {
  "use strict";
  var h = cce.h;
  function slug(s) { return (s || "task").toLowerCase().replace(/[^a-z0-9一-鿿]+/g, "-").replace(/^-|-$/g, "").slice(0, 40); }

  w.cce.handoffCard = function (item) {
    var data = cce.parseData(item);
    var task = null, held = false, editing = false, mine = false, busy = false, timer = 0;
    var deadline = data.deadline ? Date.parse(data.deadline) : (data.autoSendSeconds ? Date.parse(item.time) + data.autoSendSeconds * 1000 : 0);

    var el = h("section", { class: "hcard", role: "group", "aria-label": "委派交接卡片" });
    var title = h("div", { class: "ttl grow ellipsis" }, item.text || "委派");
    var badge = h("span", { class: "badge" });
    var problem = h("div", { class: "problem" });
    var goal = h("div", { class: "goal" });
    var goalEd = h("textarea", { class: "hidden", rows: 3, "aria-label": "目標" });
    var titleEd = h("input", { type: "text", class: "ed hidden", "aria-label": "任務標題" });
    var doneEl = h("div", { class: "done" });
    var doneEd = h("input", { type: "text", class: "ed hidden", "aria-label": "完成條件", placeholder: "完成條件" });
    var chipsEl = h("div", { class: "chips" });
    var expand = h("div", { class: "expand hidden" });
    var picker = cce.targetPicker({ key: "handoff", onChange: touch });
    var wtIn = h("input", { type: "checkbox", "aria-label": "isolated worktree", onchange: function () { touch(); paintWt(); } });
    var wtBranch = h("span", { class: "chip mono" });
    var modeSel = h("select", { "aria-label": "執行方式", onchange: touch },
      h("option", { value: "interactive" }, "新分頁（可看）"), h("option", { value: "headless" }, "背景執行"));
    var sup = h("textarea", { rows: 2, placeholder: "補充說明…（可貼上圖片）", "aria-label": "補充說明" });
    var thumbs = h("div", { class: "thumbs" });
    var imgs = cce.attachImages(sup, thumbs, { onChange: touch });
    var count = h("span", { class: "count" });
    var bSend = h("button", { class: "btn primary", type: "button", onclick: send }, cce.icon("send"), "送出 ", h("kbd", {}, "Ctrl+Enter"));
    var bEdit = h("button", { class: "btn", type: "button", onclick: toggleEdit }, cce.icon("pencil"), "改內容");
    var bMine = h("button", { class: "btn", type: "button", onclick: doMine }, cce.icon("terminal"), "我自己來");
    var bCancel = h("button", { class: "btn danger", type: "button", onclick: doCancel }, cce.icon("x"), "取消");

    var ctl = h("div", { class: "ctl" });
    ctl.append(
      h("div", { class: "ctlrow" }, h("span", { class: "lab" }, "交給"), picker.el,
        h("label", { class: "switch", title: "以任務命名的 git worktree 隔離修改" }, wtIn, h("span", {}, "worktree"), wtBranch), modeSel),
      sup, thumbs);
    el.append(
      h("div", { class: "hh" }, h("span", { class: "dim" }, "⇢"), title, titleEd, badge),
      problem, goal, goalEd, chipsEl, expand, doneEl, doneEd, ctl,
      h("div", { class: "foot" }, count, h("div", { class: "btns" }, bCancel, bMine, bEdit, bSend)));

    /* hold the countdown as soon as the user starts supplementing */
    function touch() {
      if (!held && task && task.state === "proposed") {
        held = true;
        cce.call("tasks.hold", { id: item.ref }).catch(function () {});
      }
      paintCount();
    }
    sup.addEventListener("input", touch);
    [goalEd, titleEd, doneEd].forEach(function (x) { x.addEventListener("input", touch); });
    cce.ctrlEnter(el, send);

    function branchName() {
      return data.branch || (task && task.worktree ? task.worktree : "") || "task/" + slug(task && task.title || item.text);
    }
    function paintWt() { wtBranch.textContent = wtIn.checked ? "⎇ " + branchName() : "共用目前資料夾"; wtBranch.classList.toggle("on", wtIn.checked); }

    function chip(label, onclick, cls) { return h("button", { class: "chip" + (cls ? " " + cls : ""), type: "button", onclick: onclick }, label); }
    var shown = "";
    function showExpand(kind) {
      if (shown === kind) { shown = ""; expand.classList.add("hidden"); paintChips(); return; }
      shown = kind; cce.clear(expand); expand.classList.remove("hidden");
      var p = task.handoff || {};
      if (kind === "summary") expand.textContent = p.summary || "（沒有摘要）";
      else (p.logs || []).forEach(function (l) { expand.appendChild(h("pre", {}, l)); });
      paintChips();
    }
    function paintChips() {
      cce.clear(chipsEl);
      var p = task.handoff || {};
      if (p.summary) chipsEl.appendChild(chip("摘要", function () { showExpand("summary"); }, shown === "summary" ? "on" : ""));
      (p.files || []).forEach(function (f) {
        var r = f.startLine ? ":" + f.startLine + (f.endLine && f.endLine !== f.startLine ? "–" + f.endLine : "") : "";
        chipsEl.appendChild(h("span", { class: "chip mono", title: f.path }, "▤ " + f.path.split(/[\\/]/).slice(-2).join("/") + r));
      });
      if ((p.logs || []).length) chipsEl.appendChild(chip("紀錄 " + p.logs.length, function () { showExpand("logs"); }, shown === "logs" ? "on" : ""));
      (p.artifacts || []).forEach(function (id) { chipsEl.appendChild(chip("▣ 成品 " + id, function () { cce.openArtifact(id); })); });
      (p.images || []).forEach(function (i) { chipsEl.appendChild(h("span", { class: "chip mono", title: i }, "▨ " + i.split(/[\\/]/).pop())); });
    }

    function settled() { return task && task.state !== "proposed"; }
    function paint() {
      if (!task) return;
      title.textContent = task.title || item.text;
      badge.textContent = cce.stateLabel[task.state] || task.state;
      badge.className = "badge s-" + task.state;
      el.dataset.state = task.state;
      el.classList.toggle("settled", settled());
      problem.classList.toggle("hidden", !data.problem);
      problem.textContent = data.problem ? "偵測到的問題 · " + data.problem : "";
      goal.textContent = task.goal || "";
      cce.clear(doneEl);
      if (task.doneWhen) doneEl.append(h("b", {}, "完成條件"), task.doneWhen);
      doneEl.classList.toggle("hidden", editing || !task.doneWhen);
      [titleEd, goalEd, doneEd].forEach(function (x) { x.classList.toggle("hidden", !editing); });
      title.classList.toggle("hidden", editing); goal.classList.toggle("hidden", editing);
      bEdit.textContent = editing ? "完成編輯" : "改內容";
      paintChips(); paintWt(); paintCount();
      var s = settled();
      [bSend, bEdit, bMine, bCancel, sup, wtIn, modeSel].forEach(function (b) { b.disabled = s || busy; });
      picker.el.style.pointerEvents = s ? "none" : "";
      ctl.classList.toggle("hidden", s && !sup.value && !imgs.paths().length);
      [bSend, bEdit, bMine, bCancel].forEach(function (b) { b.classList.toggle("hidden", !!s); });
    }
    function paintCount() {
      if (!task) { count.textContent = ""; return; }
      if (settled()) {
        count.className = "count held";
        count.textContent = mine ? "你自己來 · 已切到該分頁" : ({ cancelled: "已取消", failed: "送出失敗" }[task.state] || "已送出 · 在右側「任務」追蹤");
        return;
      }
      if (held || editing) { count.className = "count held"; count.textContent = "已暫停自動送出 · 補充完成後按「送出」"; return; }
      if (!deadline) { count.className = "count held"; count.textContent = "等你確認"; return; }
      var n = Math.ceil((deadline - Date.now()) / 1000);
      count.className = "count";
      count.textContent = n > 0 ? n + " 秒後送出 · 開始補充就暫停" : "送出中…";
    }
    function tick() { paintCount(); if (!deadline || held || settled() || Date.now() > deadline + 5000) clearInterval(timer); }

    function toggleEdit() {
      if (!editing) { titleEd.value = task.title || ""; goalEd.value = task.goal || ""; doneEd.value = task.doneWhen || ""; }
      else { task.title = titleEd.value; task.goal = goalEd.value; task.doneWhen = doneEd.value; }
      editing = !editing;
      if (editing) touch();
      paint();
      if (editing) goalEd.focus();
    }
    function send() {
      if (!task || settled() || busy) return;
      if (imgs.pending()) return cce.toast("圖片還在儲存，稍等一下", "warn");
      if (editing) { task.title = titleEd.value; task.goal = goalEd.value; task.doneWhen = doneEd.value; editing = false; }
      var t = picker.get(), p = Object.assign({}, task.handoff || {});
      var note = sup.value.trim();
      if (note) p.notes = (p.notes ? p.notes + "\n\n" : "") + note;
      p.images = (p.images || []).concat(imgs.paths());
      var edit = { title: task.title, goal: task.goal, doneWhen: task.doneWhen, agent: t.agent, model: t.model || "",
        mode: modeSel.value, isolate: wtIn.checked, handoff: p };
      busy = true; paint();
      cce.guard(cce.call("tasks.confirm", { id: item.ref, edit: edit }), "已送出：" + task.title).then(function (r) {
        busy = false;
        if (r && r.id) task = r; else task.state = "queued";
        sup.value = ""; imgs.clear(); paint();
      }, function () { busy = false; paint(); });
    }
    function doMine() {
      cce.guard(cce.call("tasks.cancel", { id: item.ref })).then(function () {
        mine = true; task.state = "cancelled"; paint();
        cce.focusSession(task.proposedBy || item.session);
      }, function () {});
    }
    function doCancel() {
      cce.guard(cce.call("tasks.cancel", { id: item.ref }), "已取消委派").then(function () { task.state = "cancelled"; paint(); }, function () {});
    }

    function setTask(t) {
      var first = !task;
      task = t;
      if (first) {
        picker.set({ agent: t.agent || "claude", model: t.model || "" }, true);
        wtIn.checked = data.isolate != null ? !!data.isolate : !!t.worktree;
        modeSel.value = t.mode || "interactive";
        if (deadline && t.state === "proposed") timer = setInterval(tick, 250);
      }
      paint();
    }
    cce.call("tasks.get", { id: item.ref }).then(setTask, function (e) {
      goal.textContent = "讀不到任務：" + (e && e.message || e);
    });
    return {
      el: el,
      update: function (it) { item = it; data = cce.parseData(it); },
      onTask: function (t) {
        if (t.id !== item.ref || busy) return;
        var was = task && task.state;
        setTask(Object.assign({}, task || {}, t));
        if (was === "proposed" && t.state !== "proposed") clearInterval(timer);
      }
    };
  };
})(window);
