/* Shared by every renderer page. Protocol with the panel (parent window):
 *   renderer -> panel : {cce:"ready"}   {cce:"anchor", anchor, label}
 *   panel -> renderer : {cce:"render", kind, title, text, files, image, comments:[{anchor,n}], pick}
 *                       {cce:"mark", comments}   {cce:"focus", anchor}   {cce:"pick", pick}
 * Anchors: "line:12" | "line:12-14" (source lines), "el:<css path>" (HTML), "xy:0.41,0.33" (image). */
(function (w) {
  "use strict";
  var CCER = (w.CCER = { handlers: {} });
  CCER.post = function (m) { try { parent.postMessage(m, "*"); } catch (e) {} };
  CCER.on = function (type, fn) { CCER.handlers[type] = fn; };
  CCER.range = function (anchor) {
    var m = /^line:(\d+)(?:-(\d+))?$/.exec(anchor || "");
    return m ? [+m[1], +(m[2] || m[1])] : null;
  };
  CCER.blockOf = function (node) {
    while (node && node.nodeType !== 1) node = node.parentNode;
    return node && node.closest ? node.closest("[data-line]") : null;
  };
  CCER.lineAnchor = function (el) {
    var r = (el.dataset.line || "").split("-");
    return r[0] ? "line:" + r[0] + (r[1] && r[1] !== r[0] ? "-" + r[1] : "") : "";
  };
  CCER.labelOf = function (el) {
    var t = (el.textContent || "").replace(/\s+/g, " ").trim();
    return el.tagName.toLowerCase() + (t ? " · " + (t.length > 28 ? t.slice(0, 28) + "…" : t) : "");
  };
  /* highlight source-line blocks that have comments */
  CCER.markLines = function (root, comments) {
    Array.prototype.forEach.call(root.querySelectorAll("[data-line].cmt"), function (e) { e.classList.remove("cmt"); e.removeAttribute("data-n"); });
    (comments || []).forEach(function (c) {
      var r = CCER.range(c.anchor); if (!r) return;
      var best = null;
      Array.prototype.forEach.call(root.querySelectorAll("[data-line]"), function (e) {
        var b = e.dataset.line.split("-").map(Number), s = b[0], t = b[1] || b[0];
        if (s <= r[1] && t >= r[0] && (!best || (t - s) < (best.t - best.s))) best = { e: e, s: s, t: t };
      });
      if (best) { best.e.classList.add("cmt"); best.e.dataset.n = best.e.dataset.n ? best.e.dataset.n + "," + c.n : c.n; best.e.title = "留言 #" + best.e.dataset.n; }
    });
  };
  /* click or select text in a rendered source-mapped document -> anchor */
  CCER.enableLinePick = function (root) {
    var sel = null;
    function choose(el) {
      if (sel) sel.classList.remove("sel");
      sel = el; el.classList.add("sel");
      CCER.post({ cce: "anchor", anchor: CCER.lineAnchor(el), label: CCER.labelOf(el) });
    }
    root.addEventListener("click", function (e) {
      if (e.target.closest("a")) e.preventDefault();
      var s = w.getSelection && w.getSelection();
      if (s && !s.isCollapsed) return; /* mouseup handler takes it */
      var b = CCER.blockOf(e.target); if (b) choose(b);
    });
    root.addEventListener("mouseup", function () {
      var s = w.getSelection(); if (!s || s.isCollapsed) return;
      var a = CCER.blockOf(s.anchorNode), z = CCER.blockOf(s.focusNode);
      if (!a || !z) return;
      var ra = a.dataset.line.split("-").map(Number), rz = z.dataset.line.split("-").map(Number);
      var from = Math.min(ra[0], rz[0]), to = Math.max(ra[1] || ra[0], rz[1] || rz[0]);
      if (sel) sel.classList.remove("sel");
      var txt = s.toString().replace(/\s+/g, " ").trim();
      CCER.post({ cce: "anchor", anchor: "line:" + from + (to !== from ? "-" + to : ""), label: "「" + (txt.length > 26 ? txt.slice(0, 26) + "…" : txt) + "」" });
    });
    CCER.on("focus", function (m) {
      var r = CCER.range(m.anchor); if (!r) return;
      var t = root.querySelector('[data-line^="' + r[0] + '-"],[data-line="' + r[0] + '"]');
      if (!t) {
        Array.prototype.some.call(root.querySelectorAll("[data-line]"), function (e) {
          var b = e.dataset.line.split("-").map(Number); if (b[0] <= r[0] && (b[1] || b[0]) >= r[0]) { t = e; return true; } return false;
        });
      }
      if (t) { t.scrollIntoView({ block: "center" }); t.classList.remove("flash"); void t.offsetWidth; t.classList.add("flash"); }
    });
  };
  w.addEventListener("message", function (e) {
    if (e.source !== parent) return;
    var m = e.data; if (!m || !m.cce) return;
    var fn = CCER.handlers[m.cce]; if (fn) fn(m);
    if (m.cce === "pick") document.body.classList.toggle("pick", !!m.pick);
    if (m.cce === "render") document.body.classList.toggle("pick", m.pick !== false);
  });
  w.addEventListener("load", function () { CCER.post({ cce: "ready" }); });
})(window);
