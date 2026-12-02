/* Small, safe markdown renderer. All text is HTML-escaped first; only a fixed
 * set of tags is ever produced and URLs are scheme-checked, so no sanitizer is
 * needed. With opts.lines every block carries data-line="start-end" (1-based
 * source lines) so comments can anchor to the markdown source. */
(function (root) {
  "use strict";
  function esc(s) {
    return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
  }
  function safeUrl(u, img) {
    u = u.replace(/&amp;/g, "&").trim();
    var m = /^([a-z][a-z0-9+.-]*):/i.exec(u);
    if (!m) return u.indexOf("//") === 0 ? "" : u;
    var s = m[1].toLowerCase();
    if (s === "http" || s === "https" || (s === "mailto" && !img)) return u;
    if (img && s === "data" && /^data:image\/(png|jpe?g|gif|webp);/i.test(u)) return u;
    return "";
  }
  function attrUrl(v) { return esc(v); }
  function inline(src) {
    var codes = [];
    var s = src.replace(/(`+)([^`]|[^`][\s\S]*?[^`])\1(?!`)/g, function (_, __, c) {
      codes.push(c.trim());
      return "\x00" + (codes.length - 1) + "\x00";
    });
    s = esc(s);
    s = s.replace(/!\[([^\]]*)\]\(([^)\s]+)\)/g, function (m, alt, u) {
      var v = safeUrl(u, true);
      return v ? '<img alt="' + alt + '" src="' + attrUrl(v) + '">' : m;
    });
    s = s.replace(/\[([^\]]+)\]\(([^)\s]+)(?:\s+&quot;.*?&quot;)?\)/g, function (m, t, u) {
      var v = safeUrl(u, false);
      return v ? '<a href="' + attrUrl(v) + '" target="_blank" rel="noopener noreferrer">' + t + "</a>" : m;
    });
    s = s.replace(/(^|[\s(])(https?:\/\/[^\s<)]+[^\s<).,;:!?])/g, function (m, p, u) {
      return p + '<a href="' + u + '" target="_blank" rel="noopener noreferrer">' + u + "</a>";
    });
    s = s.replace(/\*\*([^*\n]+?)\*\*|__([^_\n]+?)__/g, function (m, a, b) { return "<strong>" + (a || b) + "</strong>"; });
    s = s.replace(/(^|[^*\w])\*([^*\n]+?)\*(?!\*)/g, "$1<em>$2</em>");
    s = s.replace(/(^|[^_\w])_([^_\n]+?)_(?![_\w])/g, "$1<em>$2</em>");
    s = s.replace(/~~([^~\n]+?)~~/g, "<del>$1</del>");
    s = s.replace(/\x00(\d+)\x00/g, function (_, i) { return "<code>" + esc(codes[+i]) + "</code>"; });
    return s;
  }
  var reFence = /^(\s*)(`{3,}|~{3,})\s*([\w+#.-]*)[^\n]*$/;
  var reHead = /^(#{1,6})\s+(.*?)\s*#*\s*$/;
  var reHr = /^\s{0,3}([-*_])(\s*\1){2,}\s*$/;
  var reList = /^(\s*)([-*+]|\d+[.)])\s+(.*)$/;
  var reTableSep = /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/;
  var reBlank = /^\s*$/;

  function cells(line) {
    line = line.trim().replace(/^\|/, "").replace(/\|$/, "");
    return line.split(/(?<!\\)\|/).map(function (c) { return c.trim().replace(/\\\|/g, "|"); });
  }
  function indentOf(s) { return s.match(/^\s*/)[0].length; }
  function blocks(lines, base, o) {
    var out = [], i = 0, n = lines.length;
    function attr(a, b) { return o.lines ? ' data-line="' + (base + a + 1) + "-" + (base + b + 1) + '"' : ""; }
    while (i < n) {
      var ln = lines[i], m;
      if (reBlank.test(ln)) { i++; continue; }
      if ((m = reFence.exec(ln))) {
        var ind = m[1].length, fence = m[2], lang = m[3], j = i + 1, body = [];
        var closer = new RegExp("^\\s*" + fence[0] + "{" + fence.length + ",}\\s*$");
        while (j < n && !closer.test(lines[j])) {
          body.push(lines[j].slice(Math.min(ind, indentOf(lines[j])))); j++;
        }
        out.push('<pre data-lang="' + esc(lang) + '"' + attr(i, Math.min(j, n - 1)) + "><code>" + esc(body.join("\n")) + "</code></pre>");
        i = j + 1; continue;
      }
      if ((m = reHead.exec(ln))) {
        out.push("<h" + m[1].length + attr(i, i) + ">" + inline(m[2]) + "</h" + m[1].length + ">"); i++; continue;
      }
      if (reHr.test(ln)) { out.push("<hr" + attr(i, i) + ">"); i++; continue; }
      if (/^\s{0,3}>/.test(ln)) {
        var q = [], j2 = i;
        while (j2 < n && /^\s{0,3}>/.test(lines[j2])) { q.push(lines[j2].replace(/^\s{0,3}>\s?/, "")); j2++; }
        out.push("<blockquote" + attr(i, j2 - 1) + ">" + blocks(q, base + i, o) + "</blockquote>"); i = j2; continue;
      }
      if (ln.indexOf("|") >= 0 && i + 1 < n && reTableSep.test(lines[i + 1]) && lines[i + 1].indexOf("-") >= 0) {
        var head = cells(ln), j3 = i + 2, rows = [];
        while (j3 < n && lines[j3].indexOf("|") >= 0 && !reBlank.test(lines[j3])) { rows.push(cells(lines[j3])); j3++; }
        var t = "<table" + attr(i, j3 - 1) + "><thead><tr>" + head.map(function (c) { return "<th>" + inline(c) + "</th>"; }).join("") + "</tr></thead><tbody>";
        rows.forEach(function (r) { t += "<tr>" + head.map(function (_, k) { return "<td>" + inline(r[k] || "") + "</td>"; }).join("") + "</tr>"; });
        out.push(t + "</tbody></table>"); i = j3; continue;
      }
      if ((m = reList.exec(ln))) {
        var indent = m[1].length, ordered = /\d/.test(m[2]), items = [], j4 = i;
        while (j4 < n) {
          var lm = reList.exec(lines[j4]);
          if (lm && lm[1].length === indent) { items.push({ start: j4, text: [lm[3]], sub: [] }); j4++; continue; }
          if (reBlank.test(lines[j4])) break;
          if (items.length && indentOf(lines[j4]) > indent) {
            var cur = items[items.length - 1];
            (reList.test(lines[j4]) || cur.sub.length ? cur.sub : cur.text).push(lines[j4].trim() === lines[j4] ? lines[j4] : lines[j4]); j4++; continue;
          }
          break;
        }
        var tag = ordered ? "ol" : "ul", h = "<" + tag + attr(i, j4 - 1) + ">";
        items.forEach(function (it, idx) {
          var end = idx < items.length - 1 ? items[idx + 1].start - 1 : j4 - 1;
          var txt = it.text.join(" "), cls = "", pre = "", tm = /^\[([ xX])\]\s+(.*)$/.exec(txt);
          if (tm) { cls = ' class="task"'; pre = '<input type="checkbox" disabled' + (tm[1] !== " " ? " checked" : "") + ">"; txt = tm[2]; }
          var sub = it.sub.length ? blocks(it.sub.map(function (s) { return s.slice(Math.min(indent + 2, indentOf(s))); }), base + it.start + 1, o) : "";
          h += "<li" + cls + attr(it.start, end) + ">" + pre + inline(txt) + sub + "</li>";
        });
        out.push(h + "</" + tag + ">"); i = j4; continue;
      }
      var p = [ln], j5 = i + 1;
      while (j5 < n && !reBlank.test(lines[j5]) && !reFence.test(lines[j5]) && !reHead.test(lines[j5]) && !reHr.test(lines[j5]) &&
             !/^\s{0,3}>/.test(lines[j5]) && !reList.test(lines[j5])) { p.push(lines[j5]); j5++; }
      out.push("<p" + attr(i, j5 - 1) + ">" + inline(p.join("\n")).replace(/\n/g, "<br>") + "</p>");
      i = j5;
    }
    return out.join("\n");
  }
  function render(src, opts) {
    return blocks(String(src == null ? "" : src).replace(/\r\n?/g, "\n").split("\n"), 0, opts || {});
  }
  /* mermaid: lazy-load vendor/mermaid.min.js when it exists; otherwise the
   * block stays a code block with a note. */
  var mermaidLoad;
  function loadMermaid() {
    if (root.mermaid) return Promise.resolve(root.mermaid);
    if (!mermaidLoad) mermaidLoad = new Promise(function (res, rej) {
      var s = document.createElement("script");
      s.src = (root.CCE_BASE || "") + "vendor/mermaid.min.js";
      s.onload = function () {
        try { root.mermaid.initialize({ startOnLoad: false, theme: "dark", securityLevel: "strict" }); } catch (e) {}
        res(root.mermaid);
      };
      s.onerror = function () { mermaidLoad = null; rej(new Error("no mermaid")); };
      document.head.appendChild(s);
    });
    return mermaidLoad;
  }
  function hydrate(el) {
    var list = el.querySelectorAll('pre[data-lang="mermaid"]');
    if (!list.length) return;
    loadMermaid().then(function (m) {
      list.forEach(function (pre, i) {
        Promise.resolve(m.render("mmd" + Date.now() + i, pre.textContent)).then(function (r) {
          var d = document.createElement("div"); d.className = "mermaid-out"; d.innerHTML = r.svg;
          if (pre.dataset.line) d.dataset.line = pre.dataset.line;
          pre.replaceWith(d);
        }).catch(function () {});
      });
    }).catch(function () {
      list.forEach(function (pre) {
        if (pre.nextElementSibling && pre.nextElementSibling.className === "note") return;
        var n = document.createElement("div"); n.className = "note";
        n.textContent = "未內建 mermaid 繪圖庫，顯示原始碼";
        pre.after(n);
      });
    });
  }
  root.md = { render: render, inline: inline, esc: esc, hydrate: hydrate, loadMermaid: loadMermaid };
})(typeof window !== "undefined" ? window : globalThis);
