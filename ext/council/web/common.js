"use strict";
/* Shared bridge for the council pages.
 * Page -> Go:  window.mygo.call("cce.Call", "ext.call", {ext:"ext.council", view, method, args})
 * Go -> page:  JS event "cce.ext" {ext, view, msg}; msg is one of the shapes below
 * Go -> page:  {type:"snapshot", state} | {type:"event", id, event} | {type:"list", councils}
 * Also runs as an artifact (window.cce.artifact) and in a plain browser (sample data). */
/* iframes get no bridge from the host: borrow the (same-origin) parent's. */
if(!window.mygo){try{if(window.parent!==window&&window.parent.mygo)window.mygo=window.parent.mygo}catch(e){}}
const $ = (s, r) => (r || document).querySelector(s);
const esc = (s) => String(s == null ? "" : s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const fmtTok = (n) => (n >= 1000 ? (n / 1000).toFixed(n >= 10000 ? 0 : 1) + "k" : String(n || 0));
const STATUS_ZH = { planning: "組成中", running: "進行中", done: "完成", failed: "失敗", stopped: "已中止" };
const OUTCOME_ZH = { converged: "已收斂", round_limit: "達輪數上限", budget: "預算用盡", stopped: "已中止", failed: "失敗" };
const PHASE_ZH = { plan: "組成議會", opening: "開場陳述", draft: "主席草案", vote: "表決與修正", final: "主席定案", done: "本輪完成" };
const SEAT_ZH = { active: "出席中", standby: "待命", retired: "已退席" };
const VOTE_ZH = { approve: "贊成", amend: "附修正案", reject: "反對" };
const SEV_ZH = { major: "重大", minor: "次要" };
const ISSUE_ZH = { open: "未解決", resolved: "已解決", disputed: "有爭議" };
const AGENT_COLOR = { claude: "#E8A66B", codex: "#8EE0B5", grok: "#C9C9C9", opencode: "#9CB8FF", agy: "#B79CFF" };
const modelColor = (m) => AGENT_COLOR[String(m || "").split(":")[0]] || "#ADADAD";

function decodeFile(v) {
  if (v == null) return null;
  if (typeof v === "object" && !Array.isArray(v)) return v;
  if (typeof v !== "string") return null;
  try { return JSON.parse(v); } catch (e) { /* maybe base64 */ }
  try { return JSON.parse(new TextDecoder().decode(Uint8Array.from(atob(v), (c) => c.charCodeAt(0)))); } catch (e) { return null; }
}
function artifactState() {
  const a = window.cce && window.cce.artifact;
  if (!a || !a.versions || !a.versions.length) return null;
  return decodeFile(a.versions[a.versions.length - 1].files["council.json"]);
}

const Council = {
  state: null, list: [], id: "", onChange: null, onPrefill: null, standalone: false,
  view: (/\/panel\/([^/]+)\//.exec(location.pathname) || [])[1] || "",
  async call(method, params) {
    if (window.mygo && window.mygo.call) return window.mygo.call("cce.Call", "ext.call", { ext: "ext.council", view: this.view, method, args: params || {} });
    return Mock.call(method, params || {});
  },
  async init(onChange) {
    this.onChange = onChange;
    const art = artifactState();
    if (art) { this.standalone = true; this.state = art; onChange(); return; }
    const q = new URLSearchParams(location.search);
    this.id = q.get("id") || "";
    const handle = (m) => {
      if (!m || typeof m !== "object") return;
      if (m.type === "list") { this.list = m.councils || []; if (!this.id && this.list[0]) this.pick(this.list[0].id); else onChange(); }
      else if (m.type === "prefill" && m.prefill) { if (this.onPrefill) this.onPrefill(m.prefill); }
      else if (m.type === "snapshot" && m.state && (!this.id || this.id === m.state.id)) { this.id = m.state.id; this.state = m.state; onChange(); }
    };
    if (window.mygo && window.mygo.on) window.mygo.on("cce.ext", (p) => { if (p && p.ext === "ext.council") handle(p.msg); });
    window.addEventListener("message", (e) => handle(e.data));
    try { this.list = (await this.call("list")) || []; } catch (e) { this.list = []; }
    if (!this.id && this.list[0]) this.id = this.list[0].id;
    if (this.id) await this.pick(this.id); else onChange();
    try { const pf = await this.call("takePrefill"); if (pf && this.onPrefill) this.onPrefill(pf); } catch (e) { /* none pending */ }
  },
  async pick(id) {
    this.id = id;
    try { this.state = await this.call("get", { id }); } catch (e) { this.state = null; }
    this.onChange();
  },
};

/* ---- sample data (plain browser) ---- */
const Mock = (function () {
  const seats = [
    { id: "veteran-player", name: "老玩家", stance: "在乎既有手感與規則一致", boundaries: ["以既有資料為準，不自行編造設定"], entryRound: 1, model: "claude:sonnet", origin: "initial", reason: "最熟悉現有系統的人", status: "active" },
    { id: "rules-lawyer", name: "規則律師", stance: "找規則漏洞與邊界情況", boundaries: ["只引用給定資料"], entryRound: 1, model: "codex:", origin: "initial", reason: "專挑邊界情況", status: "active" },
    { id: "art-director", name: "美術指導", stance: "視覺與品牌一致", boundaries: ["不評論未提供的素材"], entryRound: 2, model: "grok:", origin: "initial", reason: "主觀角色，第 2 輪進場", status: "active", tags: ["art"] },
    { id: "outsider-1", name: "外部視角", stance: "沒有包袱的新手", boundaries: ["不編造事實"], entryRound: 3, model: "claude:opus", origin: "breaker", reason: "R2 膠著，導入外部視角", status: "standby" },
  ];
  const mk = (n, maj, min, a, m, r, fo) => ({ n, focus: fo, phase: "done", speakers: seats.filter((s) => s.entryRound <= n).map((s) => s.id), openings: seats.filter((s) => s.entryRound <= n).map((s) => ({ seat: s.id, proposal: s.name + " 的第 " + n + " 輪提案。", issues: [] })), draft: "# 草案 v" + n + "\n\n- 規則 A\n- 規則 B" + (n > 1 ? "\n- 新增：邊界處理" : ""), votes: seats.filter((s) => s.entryRound <= n).map((s, i) => ({ seat: s.id, vote: i === 0 ? "reject" : "amend", reason: "理由", amendments: [{ text: "修正", against: "veteran-player" }], standing: [] })), final: "# 定稿 R" + n, summary: "摘要", majors: maj, minors: min, approve: a, amend: m, reject: r, deadlocked: n === 2, breaker: n === 2 ? "outsider-1" : "", usage: { inputTokens: 9000, outputTokens: 3000, calls: 9 } });
  const st = { id: "c-sample000001", title: "示範：新手教學流程審查", problem: "審查新手教學", status: "running", phase: "opening", round: 3, maxRounds: 3, chair: "claude:opus", seats, agenda: ["核心操作與規則", "系統與邊界情況", "體驗與表現"],
    issues: [
      { id: "I1", seat: "rules-lawyer", severity: "major", area: "規則", text: "第 3 步與第 5 步互相矛盾", status: "open", round: 1, against: "veteran-player" },
      { id: "I2", seat: "veteran-player", severity: "major", area: "手感", text: "教學太長 [UNVERIFIED]", status: "resolved", round: 1, resolvedRound: 2, unverified: true },
      { id: "I3", seat: "art-director", severity: "minor", area: "視覺", text: "按鈕配色與品牌不一致", status: "open", round: 2, against: "rules-lawyer" },
      { id: "I4", seat: "rules-lawyer", severity: "minor", area: "文案", text: "用詞不一致", status: "disputed", round: 2 },
    ],
    rounds: [mk(1, 4, 2, 0, 2, 1, "核心操作與規則"), mk(2, 4, 3, 0, 3, 0, "系統與邊界情況"), { ...mk(3, 0, 0, 0, 0, 0, "體驗與表現"), phase: "vote", majors: 0, minors: 0, votes: [], final: "" }],
    relations: [{ from: "rules-lawyer", to: "veteran-player", kind: "issue", count: 2 }, { from: "art-director", to: "rules-lawyer", kind: "issue", count: 1 }, { from: "veteran-player", to: "chair", kind: "reject", count: 2 }],
    usage: { inputTokens: 52000, outputTokens: 17000, calls: 31 }, seatUsage: { chair: { inputTokens: 20000, outputTokens: 8000, calls: 9 }, "veteran-player": { inputTokens: 12000, outputTokens: 3000, calls: 6 } }, budget: 400000, final: "" };
  return { call: async (m) => (m === "list" ? [{ id: st.id, title: st.title, status: st.status }] : m === "get" ? st : m === "takePrefill" ? null : { ok: true }) };
})();
