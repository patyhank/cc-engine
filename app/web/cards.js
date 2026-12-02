/* Floating cards over the terminal (cards.html?session=<id>): the things the
 * transcript pane used to be the only place for when it is hidden: handoff
 * cards (delegation proposals), extension notices and a "waiting for you"
 * banner. Same renderer and actions as output.js (cce.handoffCard). Reports its
 * content height to the host (ui.cardsSize) so the WebView is sized to fit and
 * is a 1px sliver when there is nothing to show. */
(function () {
  "use strict";
  var h = cce.h;
  var stack = document.getElementById("stack");
  var session = cce.q.get("session") || "";
  var entries = {}, dismissed = {}, blockedShown = false, lastH = -1, agents = [], sessionInfo = {};
  var SETTLE_MS = 2500;

  function report() {
    var n = stack.children.length;
    var hh = n ? Math.ceil(stack.getBoundingClientRect().height) : 0;
    var ww = n ? Math.ceil(stack.getBoundingClientRect().width) : 0;
    var key = hh + "x" + ww;
    if (key === lastH) return;
    lastH = key;
    cce.call("ui.cardsSize", { session: session, width: ww, height: hh }).catch(function () {});
  }
  new ResizeObserver(report).observe(stack);
  new MutationObserver(report).observe(stack, { childList: true });

  function wrap(id, inner, onClose) {
    var x = h("button", { class: "cx", type: "button", title: "關閉", "aria-label": "關閉", onclick: function () { remove(id, true); if (onClose) onClose(); } }, cce.icon("x"));
    var el = h("div", { class: "cwrap" }, inner, x);
    return el;
  }
  function remove(id, user) {
    var e = entries[id];
    if (!e) return;
    if (user) dismissed[id] = true;
    e.el.remove(); delete entries[id];
    if (e.timer) clearTimeout(e.timer);
  }

  function addHandoff(it) {
    if (dismissed[it.id]) return;
    if (entries[it.id]) { entries[it.id].card.update(it); return; }
    cce.call("tasks.get", { id: it.ref }).then(function (t) {
      if (!t || t.state !== "proposed" || entries[it.id] || dismissed[it.id]) return;
      var card = cce.handoffCard(it);
      var el = wrap(it.id, card.el);
      entries[it.id] = { el: el, card: card, kind: "handoff", ref: it.ref };
      stack.appendChild(el);
    }, function () {});
  }
  /* A card the user answered (sent / cancelled / mine) lingers briefly, then goes. */
  function onTask(t) {
    Object.keys(entries).forEach(function (id) {
      var e = entries[id];
      if (e.kind !== "handoff") return;
      e.card.onTask(t);
      if (e.ref === t.id && t.state !== "proposed" && !e.timer) e.timer = setTimeout(function () { remove(id, false); }, SETTLE_MS);
    });
  }

  function addNotice(it) {
    if (dismissed[it.id] || entries[it.id]) return;
    var b = h("div", { class: "banner" + (it.source === "error" ? " err" : ""), role: "note" },
      h("span", { class: "src" }, it.source || "通知"), h("div", { class: "md", html: md.render(it.text || "") }));
    var el = wrap(it.id, b);
    entries[it.id] = { el: el, kind: "notice" };
    stack.appendChild(el);
  }

  /* The agent is waiting on the user (permission / approval prompt in the TUI). */
  function paintBlocked(s) {
    var id = "blocked";
    if (s.state === "blocked") {
      if (entries[id] || dismissed[id]) return;
      var name = cce.agentName(s.agent, agents);
      var b = h("div", { class: "banner", role: "alert" }, h("span", { class: "src" }, "等待你"),
        h("div", {}, name + " 正在等你回應（許可 / 確認），請在終端機中操作。"));
      var el = wrap(id, b, function () { dismissed[id] = true; });
      entries[id] = { el: el, kind: "blocked" };
      stack.insertBefore(el, stack.firstChild);
    } else { delete dismissed[id]; if (entries[id]) remove(id, false); }
  }
  function header() {
    cce.call("sessions.list").then(function (list) {
      var s = (list || []).filter(function (x) { return x.id === session; })[0];
      if (s) { sessionInfo = s; paintBlocked(s); }
    }, function () {});
  }

  function start() {
    cce.agents().then(function (a) { agents = a || []; }).catch(function () {}).then(function () {
      header();
      return session ? cce.call("output.list", { session: session, limit: 300 }) : [];
    }).then(function (items) {
      (items || []).forEach(function (it) { if (it.kind === "handoff") addHandoff(it); });
    }).catch(function () {});
    cce.onEvent(function (ev) {
      if (ev.kind === "output.item" && ev.data) {
        if (ev.session && ev.session !== session) return;
        if (ev.data.kind === "handoff") addHandoff(ev.data);
        else if (ev.data.kind === "notice" && (!ev.data.session || ev.data.session === session)) addNotice(ev.data);
      } else if (ev.kind === "task" && ev.data) {
        onTask(ev.data);
        if (ev.data.state === "proposed" && (ev.data.proposedBy === session)) {
          cce.call("output.list", { session: session, limit: 50 }).then(function (items) {
            (items || []).forEach(function (it) { if (it.kind === "handoff" && it.ref === ev.data.id) addHandoff(it); });
          }, function () {});
        }
      } else if (ev.kind.indexOf("session.") === 0 && (!ev.session || ev.session === session)) header();
    });
  }
  start();
})();
