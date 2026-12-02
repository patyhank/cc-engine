(function () {
  "use strict";
  var h = cce.h;
  cce.views = cce.views || {};
  var ICON = { markdown: "¶", html: "◇", mermaid: "⌬", image: "▨", plan: "☑" };
  var KICON = { markdown: "file-text", html: "globe", mermaid: "list-tree", image: "image", plan: "check" };
  var KIND = { markdown: "文件", html: "網頁", mermaid: "圖表", image: "圖片", plan: "計畫" };
  var RENDERER = { markdown: "markdown", html: "html", mermaid: "mermaid", image: "image", plan: "plan" };
  var EXTKIND = {}; /* kind -> {url, title}, filled from ext.kinds */
  function hasRenderer(k) { return !!(RENDERER[k] || EXTKIND[k]); }
  var TEXTKIND = { markdown: 1, html: 1, mermaid: 1, plan: 1 };

  /* ---------------------------------------------------------------- helpers */
  function anchorLabel(a) {
    var m;
    if ((m = /^line:(\d+)(?:-(\d+))?$/.exec(a || ""))) return m[2] && m[2] !== m[1] ? "第 " + m[1] + "–" + m[2] + " 行" : "第 " + m[1] + " 行";
    if (/^el:/.test(a || "")) { var p = a.slice(3).split(">"); return "元素 " + p[p.length - 1].replace(/:nth-of-type\((\d+)\)/, "#$1"); }
    if ((m = /^xy:([\d.]+),([\d.]+)$/.exec(a || ""))) return "圖片 " + Math.round(m[1] * 100) + "%, " + Math.round(m[2] * 100) + "%";
    return a ? a : "整份";
  }
  function fileNames(v) {
    var k = Object.keys(v.files || {}).sort();
    var i = k.indexOf("index"); if (i > 0) { k.splice(i, 1); k.unshift("index"); }
    return k;
  }
  function isTextFile(b64) {
    var s = atob((b64 || "").slice(0, 2000));
    for (var i = 0; i < s.length; i++) { var c = s.charCodeAt(i); if (c === 0) return false; }
    return true;
  }

  /* line diff: common prefix/suffix trimmed, LCS on the middle. */
  function diffLines(a, b) {
    var s = 0, ea = a.length, eb = b.length;
    while (s < ea && s < eb && a[s] === b[s]) s++;
    while (ea > s && eb > s && a[ea - 1] === b[eb - 1]) { ea--; eb--; }
    var ops = [], i;
    for (i = 0; i < s; i++) ops.push({ t: "eq", a: i + 1, b: i + 1, x: a[i] });
    var ma = a.slice(s, ea), mb = b.slice(s, eb), n = ma.length, m = mb.length;
    if (n * m > 4e6) {
      ma.forEach(function (x, k) { ops.push({ t: "del", a: s + k + 1, x: x }); });
      mb.forEach(function (x, k) { ops.push({ t: "add", b: s + k + 1, x: x }); });
    } else {
      var W = m + 1, L = new Int32Array((n + 1) * W), p, r;
      for (p = n - 1; p >= 0; p--) for (r = m - 1; r >= 0; r--)
        L[p * W + r] = ma[p] === mb[r] ? L[(p + 1) * W + r + 1] + 1 : Math.max(L[(p + 1) * W + r], L[p * W + r + 1]);
      p = 0; r = 0;
      while (p < n || r < m) {
        if (p < n && r < m && ma[p] === mb[r]) { ops.push({ t: "eq", a: s + p + 1, b: s + r + 1, x: ma[p] }); p++; r++; }
        else if (r < m && (p >= n || L[p * W + r + 1] >= L[(p + 1) * W + r])) { ops.push({ t: "add", b: s + r + 1, x: mb[r] }); r++; }
        else { ops.push({ t: "del", a: s + p + 1, x: ma[p] }); p++; }
      }
    }
    for (i = 0; ea + (i - 0) < a.length; i++) ops.push({ t: "eq", a: ea + i + 1, b: eb + i + 1, x: a[ea + i] });
    return ops;
  }

  /* ---------------------------------------------------------------- view */
  cce.views.artifacts = {
    mount: function (root, ctx) {
      cce.call("ext.kinds").then(function (ks) {
        (ks || []).forEach(function (k) {
          EXTKIND[k.kind] = { url: "ext/" + encodeURIComponent(k.ext) + "/kind/" + encodeURIComponent(k.kind) + "/" + k.entry, title: k.title };
          KIND[k.kind] = KIND[k.kind] || k.title;
        });
        if (cur && EXTKIND[cur.kind]) renderViewer();
      }, function () {});
      var list = [], cur = null, ver = 0, tab = cce.q.get("tab") || "preview", file = "index", pending = null;
      var firstSel = true, frame = null, frameReady = false, frameMsg = null, comOpen = false, selLines = null, imgs = null, picker = null;
      var listEl = h("div", { class: "alist", role: "listbox", "aria-label": "成品列表" });
      var viewer = h("div", { class: "viewer" });
      root.append(listEl, viewer);

      /* ---------- list */
      function load() {
        var ids = ctx.projectIds();
        var sess = cce.q.get("session") || "";
        var reqs = (ids.length ? ids : [""]).map(function (p) {
          var a = {}; if (p) a.project = p; if (sess && ctx.scope !== "all") a.session = sess;
          return cce.call("artifacts.list", a).catch(function () { return []; });
        });
        return Promise.all(reqs).then(function (rs) {
          var seen = {}; list = [];
          rs.forEach(function (r) { (r || []).forEach(function (a) { if (!seen[a.id]) { seen[a.id] = 1; list.push(a); } }); });
          list.sort(function (x, y) { return new Date(y.updated) - new Date(x.updated); });
          ctx.badge("artifacts", list.length);
          renderList();
          var want = cce.q.get("artifact");
          if (!cur || !list.some(function (a) { return a.id === cur.id; })) {
            var pick = (want && list.filter(function (a) { return a.id === want; })[0]) || list[0];
            if (pick) return select(pick.id); else { cur = null; renderViewer(); }
          }
        });
      }
      function unsent(a) { return (a.comments || []).filter(function (c) { return !c.sent; }).length; }
      function renderList() {
        cce.clear(listEl);
        if (!list.length) { listEl.appendChild(h("div", { class: "empty" }, "還沒有成品。agent 用 artifact_create 產生的文件、網頁、圖表會出現在這裡。")); return; }
        var multi = ctx.projectIds().length > 1, last = null;
        list.forEach(function (a) {
          if (multi && a.project !== last) { last = a.project; listEl.appendChild(h("div", { class: "agrp" }, ctx.projectName(a.project))); }
          var v = (a.versions || []).length, un = unsent(a);
          var r = h("div", { class: "arow", role: "option", tabindex: "0", "aria-selected": String(!!cur && cur.id === a.id), onclick: function () { select(a.id); } },
            h("span", { class: "k", title: KIND[a.kind] || a.kind }, cce.icon(KICON[a.kind] || "box")),
            h("span", { class: "grow ellipsis" }, a.title),
            un ? h("span", { class: "un", title: "未送回的留言" }, "✎" + un) : null,
            h("span", { class: "meta" }, "v" + v + " · " + cce.ago(a.updated)));
          r.addEventListener("keydown", function (e) {
            if (e.key === "Enter" || e.key === " ") { e.preventDefault(); select(a.id); }
            else if (e.key === "ArrowDown" && r.nextElementSibling && r.nextElementSibling.classList.contains("arow")) { e.preventDefault(); r.nextElementSibling.focus(); }
            else if (e.key === "ArrowUp" && r.previousElementSibling && r.previousElementSibling.classList.contains("arow")) { e.preventDefault(); r.previousElementSibling.focus(); }
          });
          listEl.appendChild(r);
        });
      }
      function select(id, keepVer) {
        return cce.call("artifacts.get", { id: id }).then(function (a) {
          var first = !cur || cur.id !== id;
          cur = a;
          var latest = a.versions.length ? a.versions[a.versions.length - 1].n : 0;
          if (first || !keepVer) ver = latest;
          if (first) { comOpen = (cur.comments || []).length > 0; tab = firstSel ? tab : "preview"; firstSel = false; file = "index"; pending = null; }
          renderList(); renderViewer();
        }, function (e) { cce.toast("讀取成品失敗：" + (e && e.message || e), "err"); });
      }

      /* ---------- viewer */
      var el = {};
      function curVer() { return cur.versions.filter(function (v) { return v.n === ver; })[0] || cur.versions[cur.versions.length - 1]; }
      function curText() {
        var v = curVer(); if (!v) return "";
        var names = fileNames(v); if (names.indexOf(file) < 0) file = names[0];
        return cce.b64text(v.files[file]);
      }
      function marks() {
        return (cur.comments || []).filter(function (c) { return c.version === ver && c.anchor; })
          .map(function (c) { return { anchor: c.anchor, n: verComments().indexOf(c) + 1 }; });
      }
      function verComments() { return (cur.comments || []).filter(function (c) { return c.version === ver; }); }

      function renderViewer() {
        cce.clear(viewer); frame = null; picker = null; imgs = null;
        if (!cur) { viewer.appendChild(h("div", { class: "empty" }, "選一個成品來檢視")); return; }
        var v = curVer();
        var textual = !!TEXTKIND[cur.kind] || (v && fileNames(v).every(function (n) { return isTextFile(v.files[n]); }));
        if (cur.kind === "image") { if (tab === "code") tab = "preview"; }
        if (!hasRenderer(cur.kind) && tab === "preview") tab = "code";
        el.ver = h("select", { "aria-label": "版本", onchange: function () { ver = +el.ver.value; selLines = null; pending = null; renderViewer(); } },
          cur.versions.slice().reverse().map(function (x) {
            return h("option", { value: x.n, selected: x.n === ver }, "v" + x.n + " · " + (x.author || "") + (x.note ? " · " + x.note : ""));
          }));
        function tabBtn(id, label, disabled) {
          return h("button", { type: "button", role: "tab", disabled: disabled, "aria-selected": String(tab === id), onclick: function () { tab = id; renderViewer(); } }, label);
        }
        var hasPrev = cur.versions.length > 1 && cur.versions[0].n !== ver;
        el.fileSel = null;
        var names = v ? fileNames(v) : [];
        if (names.length > 1 && tab !== "preview") {
          el.fileSel = h("select", { "aria-label": "檔案", onchange: function () { file = el.fileSel.value; renderBody(); } },
            names.map(function (n) { return h("option", { value: n, selected: n === file }, n); }));
        }
        viewer.appendChild(h("div", { class: "vhead" },
          h("strong", { class: "ellipsis grow", title: cur.title }, cur.title), h("span", { class: "badge" }, KIND[cur.kind] || cur.kind),
          el.ver,
          h("div", { class: "vtabs", role: "tablist" },
            tabBtn("preview", "預覽", !hasRenderer(cur.kind)), tabBtn("code", "程式碼", !textual || cur.kind === "image"), tabBtn("diff", "差異", !hasPrev || !textual)),
          el.fileSel));
        el.body = h("div", { class: "vbody" });
        viewer.appendChild(el.body);
        renderBody();
        buildComments();
        buildFoot();
      }

      /* ---------- body: preview / code / diff */
      function renderBody() {
        cce.clear(el.body); frame = null; frameReady = false;
        if (tab === "preview") preview(); else if (tab === "code") code(); else diff();
      }
      function payload() {
        var v = curVer(), m = { cce: "render", kind: cur.kind, title: cur.title, comments: marks(), pick: true };
        if (cur.kind === "image") { m.image = cce.dataURL(v.files.index || v.files[fileNames(v)[0]]); return m; }
        m.text = cce.b64text(v.files.index || v.files[fileNames(v)[0]]);
        if (cur.kind === "html") {
          m.files = {};
          fileNames(v).forEach(function (n) {
            if (n === "index") return;
            var b = v.files[n], mt = cce.sniffImage(b);
            m.files[n] = mt !== "application/octet-stream" ? { kind: "url", v: "data:" + mt + ";base64," + b } : isTextFile(b) ? { kind: "text", v: cce.b64text(b) } : null;
            if (!m.files[n]) delete m.files[n];
          });
        }
        return m;
      }
      /* Extension renderers read window.cce.artifact (see pkg/extapi.ArtifactKind): the page is
       * fetched from /ext/..., given the artifact through an injected script, and shown via srcdoc
       * (same origin, so it can borrow this window's bridge). */
      function extPreview(ek) {
        var f = h("iframe", { class: "pv", title: "預覽：" + cur.title });
        f.setAttribute("sandbox", "allow-scripts allow-same-origin");
        frame = f; frameMsg = null; frameReady = false;
        el.body.appendChild(f);
        var data = JSON.stringify({ artifact: cur, version: ver }).replace(/</g, "\\u003c");
        fetch(ek.url).then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); return r.text(); }).then(function (html) {
          var inj = "<script>window.cce=" + data + ";<\/script>";
          html = /<head[^>]*>/i.test(html) ? html.replace(/<head[^>]*>/i, function (m) { return m + inj; }) : inj + html;
          if (frame === f) f.srcdoc = html;
        }, function (e) { cce.toast("載入擴充預覽失敗：" + (e && e.message || e), "err"); });
      }
      function preview() {
        if (!RENDERER[cur.kind] && EXTKIND[cur.kind]) return extPreview(EXTKIND[cur.kind]);
        frame = h("iframe", { class: "pv", src: "renderers/" + RENDERER[cur.kind] + ".html", title: "預覽：" + cur.title });
        /* html artifacts get a second, scriptable sandbox inside html.html; this one only hosts our own pages */
        frame.setAttribute("sandbox", "allow-scripts allow-same-origin");
        frameMsg = payload();
        el.body.appendChild(frame);
      }
      window.addEventListener("message", function (e) {
        if (!frame || e.source !== frame.contentWindow) return;
        var m = e.data; if (!m || !m.cce) return;
        if (m.cce === "ready") { frameReady = true; if (frameMsg) frame.contentWindow.postMessage(frameMsg, "*"); }
        else if (m.cce === "anchor") setAnchor(m.anchor, m.label || anchorLabel(m.anchor));
      });
      function toFrame(m) { if (frame && frame.contentWindow && frameReady) frame.contentWindow.postMessage(m, "*"); }

      function code() {
        var lines = curText().replace(/\r\n?/g, "\n").split("\n");
        var wrap = h("div", { class: "code", tabindex: "0", "aria-label": "原始碼" }), tb = h("table"), rows = [];
        var cm = {};
        marks().forEach(function (k) { var r = /^line:(\d+)(?:-(\d+))?$/.exec(k.anchor); if (r) for (var i = +r[1]; i <= +(r[2] || r[1]); i++) cm[i] = 1; });
        lines.forEach(function (t, i) {
          var n = i + 1;
          var tr = h("tr", { "data-l": n, class: cm[n] ? "cmt" : "" }, h("td", { class: "n", title: "點選留言，Shift 選範圍", onclick: function (e) { pickLine(n, e.shiftKey); } }, n), h("td", {}, t || " "));
          rows.push(tr); tb.appendChild(tr);
        });
        wrap.appendChild(tb); el.body.appendChild(wrap);
        el.rows = rows;
        paintSel();
        wrap.addEventListener("mouseup", function () {
          var s = getSelection(); if (!s || s.isCollapsed || !wrap.contains(s.anchorNode)) return;
          var a = s.anchorNode.parentElement && s.anchorNode.parentElement.closest("tr"), z = s.focusNode.parentElement && s.focusNode.parentElement.closest("tr");
          if (a && z) { var x = +a.dataset.l, y = +z.dataset.l; selLines = [Math.min(x, y), Math.max(x, y)]; paintSel(); lineAnchor(); }
        });
      }
      function pickLine(n, extend) {
        selLines = extend && selLines ? [Math.min(selLines[0], n), Math.max(selLines[1], n)] : [n, n];
        paintSel(); lineAnchor();
      }
      function lineAnchor() {
        var a = selLines[0] === selLines[1] ? "line:" + selLines[0] : "line:" + selLines[0] + "-" + selLines[1];
        setAnchor(a, anchorLabel(a));
      }
      function paintSel() {
        (el.rows || []).forEach(function (tr) {
          var n = +tr.dataset.l;
          tr.classList.toggle("sel", !!selLines && n >= selLines[0] && n <= selLines[1]);
        });
      }

      function diff() {
        var idx = cur.versions.findIndex(function (x) { return x.n === ver; });
        var prev = cur.versions[idx - 1], v = curVer();
        var a = cce.b64text(prev.files[file] || prev.files.index || "").replace(/\r\n?/g, "\n").split("\n");
        var b = cce.b64text(v.files[file] || v.files.index || "").replace(/\r\n?/g, "\n").split("\n");
        var ops = diffLines(a, b), keep = new Array(ops.length), i, CTX = 3, adds = 0, dels = 0;
        ops.forEach(function (o, k) { if (o.t !== "eq") { for (var j = Math.max(0, k - CTX); j <= Math.min(ops.length - 1, k + CTX); j++) keep[j] = 1; if (o.t === "add") adds++; else dels++; } });
        var wrap = h("div", { class: "code", tabindex: "0", "aria-label": "與上一版的差異" }), tb = h("table");
        wrap.appendChild(h("div", { class: "subhead" }, "v" + prev.n + " → v" + v.n, h("span", { style: "color:var(--ok)" }, "+" + adds), h("span", { style: "color:var(--err)" }, "−" + dels)));
        if (!adds && !dels) { wrap.appendChild(h("div", { class: "empty" }, "兩個版本內容相同")); el.body.appendChild(wrap); return; }
        for (i = 0; i < ops.length; i++) {
          if (!keep[i]) {
            var j = i; while (j < ops.length && !keep[j]) j++;
            (function (from, to) {
              var tr = h("tr", { class: "fold" }, h("td", { colspan: 4, onclick: function () {
                var frag = [];
                for (var k = from; k < to; k++) frag.push(row(ops[k]));
                frag.forEach(function (r) { tr.before(r); }); tr.remove();
              } }, "⋯ " + (to - from) + " 行未變更（點擊展開）"));
              tb.appendChild(tr);
            })(i, j);
            i = j - 1; continue;
          }
          tb.appendChild(row(ops[i]));
        }
        function row(o) {
          var tr = h("tr", { class: o.t === "eq" ? "" : o.t },
            h("td", { class: "n" }, o.a || ""), h("td", { class: "n", title: o.b ? "點選對新版第 " + o.b + " 行留言" : "", onclick: function () { if (o.b) pickLine(o.b, false); } }, o.b || ""),
            h("td", { class: "s" }, o.t === "add" ? "+" : o.t === "del" ? "−" : " "), h("td", {}, o.x || " "));
          return tr;
        }
        wrap.appendChild(tb); el.body.appendChild(wrap);
      }

      /* ---------- comments */
      function setAnchor(a, label) {
        pending = { anchor: a, label: label };
        comOpen = true;
        if (el.anch) { paintAnchor(); el.com.classList.remove("hidden"); el.ta && el.ta.focus(); }
      }
      function paintAnchor() {
        cce.clear(el.anch);
        if (pending) el.anch.append(h("span", { class: "chip on" }, "◎ " + pending.label), h("button", { class: "btn ghost sm", type: "button", onclick: function () { pending = null; selLines = null; paintSel(); paintAnchor(); } }, "清除"));
        else el.anch.append(h("span", { class: "dim" }, "留言位置：整份（在" + (tab === "preview" ? "預覽" : "左側行號") + "點選可指定位置）"));
      }
      function buildComments() {
        var cs = verComments(), others = (cur.comments || []).filter(function (c) { return c.version !== ver; });
        el.cl = h("div", { class: "cl scroll" });
        el.ta = h("textarea", { rows: 2, placeholder: "留言…（可貼上圖片，Ctrl+Enter 送出）", "aria-label": "留言內容" });
        var thumbs = h("div", { class: "thumbs" });
        imgs = cce.attachImages(el.ta, thumbs);
        el.anch = h("div", { class: "anch" });
        var post = h("button", { class: "btn", type: "button", onclick: submit }, "留言");
        cce.ctrlEnter(el.ta, submit);
        el.comBody = h("div", { class: "col", style: "min-height:0" }, el.cl, h("div", { class: "composer" }, el.anch, el.ta, thumbs, h("div", { class: "row" }, h("span", { class: "grow" }), post)));
        el.comBody.classList.toggle("hidden", !comOpen);
        var head = h("div", { class: "ch", role: "button", tabindex: "0", "aria-expanded": String(comOpen), onclick: toggle, onkeydown: function (e) { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); toggle(); } } },
          h("span", {}, comOpen ? "▾" : "▸"), h("strong", {}, "留言"), h("span", { class: "chip" }, cs.length), others.length ? h("span", { class: "dim" }, "另有 " + others.length + " 則在其他版本") : null);
        function toggle() { comOpen = !comOpen; buildComments(); }
        var box = h("div", { class: "vcom" }, head, el.comBody);
        if (el.com && el.com.parentNode) el.com.replaceWith(box); else viewer.appendChild(box);
        el.com = box;
        function item(c, k, old) {
          var chip = c.anchor ? h("button", { class: "chip", type: "button", title: "定位到這則留言", onclick: function () { if (c.version !== ver) { ver = c.version; renderViewer(); } toFrame({ cce: "focus", anchor: c.anchor }); focusCode(c.anchor); } }, "◎ " + anchorLabel(c.anchor)) : h("span", { class: "chip" }, "整份");
          return h("div", { class: "cm" + (old ? " old" : "") },
            h("div", { class: "top" }, h("strong", { style: "color:var(--text)" }, old ? "v" + c.version : "#" + (k + 1)), chip,
              h("span", { class: "badge s-" + (c.sent ? "done" : "blocked") }, c.sent ? "已送回" : "未送回"), h("span", {}, cce.ago(c.created))),
            h("div", { class: "tx" }, c.text),
            (c.images || []).length ? h("div", { class: "chips" }, c.images.map(function (p) { return h("span", { class: "chip mono", title: p }, "▨ " + p.split(/[\\/]/).pop()); })) : null);
        }
        if (!cs.length && !others.length) el.cl.appendChild(h("div", { class: "dim", style: "padding:4px 0 8px" }, "還沒有留言。選取文字、點選元素或行號，寫下意見後按「送回」。"));
        cs.forEach(function (c, k) { el.cl.appendChild(item(c, k, false)); });
        others.forEach(function (c) { el.cl.appendChild(item(c, 0, true)); });
        paintAnchor();
        function submit() {
          var text = el.ta.value.trim();
          if (!text) return cce.toast("請先寫下留言內容", "warn");
          if (imgs.pending()) return cce.toast("圖片還在儲存，稍等一下", "warn");
          cce.guard(cce.call("artifacts.comment", { id: cur.id, version: ver, anchor: pending ? pending.anchor : "", text: text, images: imgs.paths() }), "已留言").then(function () {
            pending = null; selLines = null;
            return select(cur.id, true);
          });
        }
      }
      function focusCode(anchor) {
        var r = /^line:(\d+)/.exec(anchor || ""); if (!r || !el.rows) return;
        var tr = el.rows[+r[1] - 1]; if (tr) { tr.scrollIntoView({ block: "center" }); tr.classList.remove("flash"); void tr.offsetWidth; tr.classList.add("flash"); }
      }

      /* ---------- footer: send back */
      function buildFoot() {
        var un = unsent(cur);
        picker = cce.targetPicker({ key: "artifact.send", sessions: true, project: cur.project, primary: true,
          mainLabel: function () { return "送回"; },
          onMain: function (t) {
            if (!un) return cce.toast("沒有未送回的留言", "warn");
            var target = { agent: t.agent, model: t.model || "" }; if (t.session) target.session = t.session;
            cce.guard(cce.call("artifacts.send", { id: cur.id, target: target }), "已送回，等候 " + cce.agentName(t.agent, []) + " 修改").then(function () { select(cur.id, true); });
          } });
        picker.setDisabled(!un);
        viewer.appendChild(h("div", { class: "vfoot" },
          h("span", { class: un ? "" : "dim" }, un ? "附上 " + un + " 則未送回的留言" : "沒有未送回的留言"), h("span", { class: "grow" }), picker.el));
      }

      /* ---------- events */
      function onEvent(ev) {
        if (ev.kind !== "artifact" || !ev.data || !ev.data.id) return;
        var a = ev.data, i = list.findIndex(function (x) { return x.id === a.id; });
        var inScope = ctx.projectIds().indexOf(a.project) >= 0 || !a.project;
        if (i >= 0) list[i] = a; else if (inScope) list.unshift(a); else return;
        list.sort(function (x, y) { return new Date(y.updated) - new Date(x.updated); });
        ctx.badge("artifacts", list.length);
        renderList();
        if (cur && cur.id === a.id) {
          var wasLatest = cur.versions.length && ver === cur.versions[cur.versions.length - 1].n, old = cur.versions.length;
          cce.call("artifacts.get", { id: a.id }).then(function (full) {
            cur = full;
            var n = full.versions.length;
            if (n > old && wasLatest) { ver = full.versions[n - 1].n; cce.toast("有新版本 v" + ver); }
            var keepTab = tab; renderViewer(); tab = keepTab;
          });
        } else if (!cur) select(a.id);
      }
      function open(id) { return select(id); }
      window.cceOpenArtifact = open;
      cce.views.artifacts.onEvent = onEvent;
      cce.views.artifacts.rescope = function () { load(); };
      load();
    }
  };
})();
