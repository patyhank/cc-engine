# cc-engine 規劃書（v0 草案）

> 狀態：探索完成，尚未開發。語言：**Go**（GUI 用 MyGo），不使用 Python、不使用 ACP。
> 日期：2026-12-02

---

## 0. 探索結論（本機實測）

### 0.1 MyGo（github.com/egoist/mygo v0.11.1，MIT，純 Go 無 cgo）
| 能力 | 結論 | 依據 |
|---|---|---|
| 原生 UI | 有 package ui，以 GPU 繪製（Windows 用 Direct3D） | ui/ |
| 終端機 | 官方 plugins/terminal，**用 libghostty-vt** 跑 ConPTY，執行時下載 dll，不需 Zig | plugins/terminal |
| 同一視窗混用網頁 | ✅ ui.WebView(c, win.NewWebView(...))，可跟終端機放在同一個 ui.Split 裡 | examples/embed-webview |
| 網頁呼叫 Go | mygo.Bind + mygo.NewEvent[T]，純 HTML 可直接用 window.mygo.call / mygo.on | docs/bindings.md |
| 終端 API | Options{Command, Dir, Env, Conn, OnTitle, OnExit, OnKey, OnDrop…}；Terminal.Send/Paste/Feed/Text/Snapshot/History/NewMirror/Resize | terminal.go |
| 外接 PTY | Options.Conn（io.ReadWriteCloser + Resize）可以接**別的程序持有的 PTY** → 可以做成 herdr 式「GUI 關掉 agent 照樣跑」 | terminal.go |
| 原生 markdown | 另有 ui/markdown、ui/chart；但 mermaid/HTML 還是交給 WebView | ui/markdown |
| 需求 | Go ≥ 1.27（本機 1.27.4 ✅）、WebView2（Win11 內建 ✅） | |

### 0.2 各 agent 的介接點（本機版本實測）
| Agent | 指令 | 無頭模式 | MCP 註冊 | Hooks / Mods | Skills 目錄 | 登入狀態檔 |
|---|---|---|---|---|---|---|
| Claude Code | claude | -p --output-format stream-json | claude mcp add -s user | ~/.claude/settings.json hooks | ~/.claude/skills | ~/.claude/.credentials.json、claude auth status |
| Codex | codex | codex exec（--json 待確認） | codex mcp add | ~/.codex/hooks.json（目前為空） | ~/.codex/skills | ~/.codex/auth.json |
| OpenCode | opencode | opencode run --format json -m p/m | opencode mcp add / opencode.jsonc | JS 外掛 ~/.config/opencode/plugins/ | ~/.config/opencode/skills（待確認） | ~/.local/share/opencode/auth.json |
| Grok Build | grok | grok -p --output-format streaming-json | grok mcp add -s user | ~/.grok/hooks/*.json（**也會讀 ~/.claude/settings.json**） | ~/.grok/skills（**也會讀 ~/.claude/skills**） | ~/.grok/auth.json、grok login |
| Antigravity | agy | agy -p --output-format stream-json --model | agy mcp add | 沒看到 hooks；有 agy plugin（待研究） | ~/.gemini/skills（待確認） | ~/.gemini/antigravity/… |

⚠ **重複觸發陷阱**：Grok 預設相容 Claude 的 hooks 和 skills。我們的 hook 腳本要從環境變數（GROK_*）判斷是誰在呼叫，或在 ~/.grok/config.toml 關掉 [compat.claude]，不然同一個事件會被記兩次。

### 0.3 參考專案可借用的點子
- **herdr**：用一個核心程序持有 PTY（GUI 可重啟）；agent 自己回報狀態（OSC 7501：working/blocked/done/error），不用去抓螢幕文字；父子 agent 樹加 wait --children；使用者正在打字時先把訊息排隊（draft_wait）；附 CLI 和 socket API，加上 skill 檔教 agent 怎麼操作。
- **claude-swap**：寫入憑證時先持有 agent 自己的鎖；把壞掉的憑證隔離起來；提供 --json 事件流和 dry-run。
- **claude-fuel**：用「還能撐多久」顯示額度，而不是只給百分比；直接讀 agent 自己的 transcript 算消耗速度。（多帳號先不做，只借用額度顯示的概念。）

---

## 1. 整體架構（單一執行檔、無常駐程序、無 CLI 模式）

```
┌──────────────────── cc-engine.exe（MyGo 原生 UI，也是 Hub）───────────────┐
│ 側欄: Sessions │ Agents/登入 │ Council │ Skills │ Tasks                  │
│ ┌──────────── Canvas（WebView：md / mermaid / HTML / 網頁 / 計畫 / 議會）──┐│
│ ├──────────── Terminal（libghostty-vt，PTY 跑在 app 內，輸入＝agent TUI）─┤│
│ └───────────────────────────────────────────────────────────────────────┘│
│ 內核：PTY 管理 │ 事件匯流排 │ 委派 │ 議會 │ Skills │ Agent 註冊表/登入狀態 │
└──────────────▲ 本機 IPC（named pipe，app 開著時才存在）───────────────────┘
               │  轉送
   cc-engine.exe mcp / cc-engine.exe hook …（給 agent 呼叫的「轉接口」，不是給人用的 CLI）
```

**只有一個執行檔 cc-engine.exe**，module 是 github.com/patyhank/cc-engine。

- **一律打開 GUI**：直接執行（沒有參數）就是打開 GUI；已經開著就把現有視窗帶到前面（MyGo 的 single instance）。所有操作都在 GUI 裡做，包括議會、委派、skills、登入，以及安裝整合。
- **轉接口：給 agent 用的隱藏入口，不算 CLI 模式**
  - 原因：agent 的 MCP（stdio）和 hooks 一定要有一個可以執行的指令，所以保留兩個入口：mcp 和 hook。
  - 它們只做**轉送**：把 stdin 的內容透過 named pipe 交給 GUI，然後把結果傳回去，本身不做任何工作。
  - **hook 事件**：GUI 沒開時，只把事件附加到 ~/.cce/inbox.jsonl 就立刻結束。不會為了一個 hook 把 GUI 叫起來，也不會拖慢 agent。
  - **MCP 工具呼叫**（delegate、council 這類需要做事的）：GUI 沒開時，**自動啟動 GUI**（可選擇最小化或縮到系統匣），等連上之後再轉送。
  - canvas_show 這類純顯示的呼叫，GUI 沒開時同樣會啟動 GUI。
- **工作都在 GUI 裡跑**：議會、委派、skills 學習都在 GUI 內以 goroutine 執行，狀態同時寫到 ~/.cce/。GUI 重新開啟時，會讀檔補上 inbox 和歷史紀錄。
- **代價**：關掉 GUI，正在跑的工作會被中止，但會記錄成 interrupted，可以重新開始。互動 agent 的 pane 也會一起結束。
  - 關閉視窗時，如果還有工作在跑，會先跳確認；也可以設定成「關閉視窗＝縮到系統匣」。

---

## 2. 互相委派（不使用 ACP）

### 2.1 三種管道
| 管道 | 用途 | 實作 |
|---|---|---|
| **MCP 工具**（主要） | 任何 agent 都能呼叫 delegate / council / skills | cc-engine.exe mcp（轉接口），stdio JSON-RPC 自己寫（只需要 initialize、tools/list、tools/call），透過各家 mcp add 註冊 |
| **Hooks / Mods**（觀測＋狀態） | 回報狀態、擷取最後回覆、記錄 skill 使用、注入上下文 | cc-engine.exe hook <agent> <event>（轉接口），從 stdin 讀 JSON 後轉給 GUI；OpenCode 用一支 JS 外掛 spawn 它 |
| **終端注入** | 把任務丟給「看得見的」互動 agent | app 對該 pane 的 PTY 做 Send/Paste（使用者正在打字時先排隊） |

### 2.2 委派模式
- **headless**：用表 0.2 的無頭指令跑，解析 stream-json，結果存到 ~/.cce/tasks/<id>/。
- **visible**：開一個新的 pane 跑互動 agent，把初始 prompt 帶進去；完成條件是該 agent 的 Stop hook 觸發，或 agent 主動呼叫 MCP 的 task_report。
- **MCP 工具**：delegate(agent, prompt, mode, cwd, model?, wait_s?) 回傳 task_id；task_wait(id, timeout)、task_result(id)、task_list()。
  - 長任務一律非同步，避免 agent 端的 MCP timeout。
- 父子樹：記錄 parent_task；提供 task_wait --children（借用 herdr 的設計）。
- 防止無限遞迴：設定 depth 上限（預設 3），並把 CCE_TASK_ID / CCE_DEPTH 寫進子程序的環境變數。

### 2.3 Agent 狀態（借用 herdr 的做法，但改用 hooks 實作）
| 事件 | 狀態 |
|---|---|
| UserPromptSubmit / 開始處理 | working |
| Notification / 權限請求 | blocked（側欄亮起提醒） |
| Stop | done（擷取最後一則訊息給 Canvas） |
| 程序結束且 exit code 非 0 | error |
沒有 hooks 的 agent（agy）改用：程序活著＋輸出靜默超過 N 秒視為 idle，作為退路。

---

## 3. GUI：輸入是終端機，輸出像 Claude App

### 3.1 Canvas 的內容來源（依優先序）
1. **MCP 工具 canvas_show(kind, content)**：kind 可以是 markdown、mermaid、html、url、plan、diff、image，agent 主動推送，最可靠。
2. **Transcript 追蹤**：Claude（hook 給的 transcript_path）、Codex（~/.codex/sessions）、Grok（grok export / sessions）、OpenCode（opencode serve 的 HTTP API 或 export，不是 ACP）；把最後一則 assistant 訊息渲染成 markdown。
3. **退路**：Terminal.Text() 快照，加上啟發式的 markdown 擷取。

### 3.2 Canvas 前端
- 嵌入式靜態頁（go:embed），套件放在 vendor 目錄裡、可離線使用：marked、DOMPurify、mermaid、highlight.js、KaTeX。
- 分頁：輸出 / 計畫 / 議會 / Diff / 網頁（不受信任的外部網址開在另一個 WebView，不給 bridge 權限）。
- Go → 頁面：mygo.NewEvent[CanvasItem]("canvas").Emit(win, item)。

### 3.3 版面
- 左側欄：Sessions（每個 pane 一行，顯示 agent 圖示和狀態燈）、Agents、Council、Skills、Tasks。
- 主區：ui.SplitVertical，上方 Canvas、下方 Terminal，比例可拖曳；可切換「終端全螢幕」。
- 終端拖放檔案（OnDrop）時把路徑貼進去；OnKey 綁定快捷鍵，例如送到議會、委派給…。

---

## 4. 議會模式（Multi-Agent Adversarial Council Review）

以 **internal/council 套件**實作，在 GUI 內執行。入口有兩個：MCP 工具（council_start/status/wait/result），以及 GUI 面板的「開議會」。所有 agent 都能用。

### 4.1 資料模型
```go
type Seat struct {
  ID, Name    string   // 例如 "veteran-player"
  Stance      string   // 立場與在乎的事
  Focus       []string // 審查視角
  Boundaries  []string // 鎖死的限制，例如「以既有資料為準，不自行編造設定」
  EntryRound  int      // 進場輪次（主觀發散型角色延後進場）
  Model       string   // provider:model，例如 "claude:opus"、"codex:gpt-5"、"grok:default"、"agy:..."（只走 CLI）
  Origin      string   // initial | breaker（破局時導入）
}
type Issue struct { ID, SeatID, Severity /*major|minor*/, Area, Text, Status /*open|resolved|deferred*/ string }
type Round struct { N int; Focus string; Openings, Votes []Statement; Draft, Final string; Majors, Minors int; Deadlocked bool }
```

### 4.2 流程
0. **組成議會（動態席次，自動、不需確認）**：
   - 主席模型讀問題和上下文，輸出 JSON：席次清單、每席的 Boundaries 和 EntryRound，以及各輪的焦點議程（例如 R1 核心操作與規則 → R2 系統與邊界情況 → R3 體驗與表現/美術）。
   - 直接開跑；GUI 即時顯示席次是怎麼選出來的（每席附「為什麼選他」的理由）。
   - 想要的話可以中途暫停、踢掉或加入席次，但不是必要步驟。
1. 每一輪 N：
   1. **開場陳述**：本輪在席的人平行發言，提出提案和缺陷，缺陷標 major 或 minor。
   2. **主席統整**：產出草案 vN，並把 Issue 去重、合併、分級。
   3. **表決＋修正案**：各席表決 approve / approve-with-amendments / reject，附修正案和**仍然成立**的 issue。
   4. **主席定案**：產出本輪定稿，計算 major/minor 的數量。
2. **收斂判定**：major = 0 且 minor ≤ 門檻，或達到輪數上限（預設 3），就結束。
3. **防膠著**：連續 2 輪 major 數量沒有下降，或 reject 過半，就判定膠著 → 主席生成一個「外部視角」的新席次（Origin=breaker）在下一輪進場。
4. **進場時機**：EntryRound 大於目前輪次的席次不發言；預設規則是主觀類角色（美術、文案、品牌）的 EntryRound 至少為 2，可以覆寫。
5. **反幻覺**：每席的 system prompt 都注入 Boundaries，加上「不確定就標 [UNVERIFIED]」；主席統整時把沒有依據的主張降級。可選擇提供 grounding 檔案或目錄，席次只能引用這些資料。
6. **輸出**：~/.cce/council/<id>/ 底下有 events.jsonl（GUI 即時顯示）、transcript.md、final.md 和 metrics.json（每輪的 major/minor 曲線、token 用量、各席使用的模型）。

### 4.3 多模型（只走 CLI，不用 API key）
- Provider 介面：Complete(ctx, sys, prompt, opts) (text, usage, error)。
- 每個實作都是呼叫各家 CLI 的無頭模式，用現有的訂閱登入：
  - claude -p --model X
  - codex exec -m X
  - opencode run -m provider/model
  - grok -p
  - agy -p --model X
- 模型字串格式為 agent:model，例如 claude:opus、codex:gpt-5、agy:gemini-x、opencode:openrouter/...。
- 路由規則：主席固定用強模型；席次混用不同家的模型，增加觀點多樣性；token 預算超過上限就停止並回報（token 數從各家 json 輸出解析）。
- 並行上限預設 4，每個 CLI 各自有排隊佇列，被限流時退避重試。
- 每次 CLI 呼叫都在臨時目錄執行，並關掉不需要的工具權限（例如只允許讀檔），避免議會成員自己去改 code。

### 4.4 GUI 議會面板（視覺化是重點）
- **議會席位圖**：半圓議場，每席一個節點，顯示名稱、立場、模型 logo、進場輪次和狀態（發言中 / 等待 / 未進場）。破局時新導入的席次用特效標示。
- **輪次時間軸**：每一輪依「開場 → 草案 → 表決 → 定案」分段，每段可展開看全文；串流中的發言即時打字顯示。
- **收斂圖**：每輪 major/minor 的數量折線圖，加上表決結果的堆疊長條（approve / amend / reject）。
- **Issue 看板**：依 open/resolved/deferred 分欄，可以依席次或嚴重度過濾，並能追蹤每個 issue 從哪一席提出、在哪一輪解決。
- **草案 diff**：vN-1 和 vN 的並排 diff，以及最終定案。
- **成本面板**：每席和每輪的 token 用量，以及預算剩餘量。
- 動作：一鍵把定案送回原本的 agent pane，或匯出成 markdown。
- 實作：Canvas 頁面訂閱 council 事件（mygo.on）；圖表用 SVG 或 mermaid 繪製，必要時加上原生的 ui/chart。

---

## 5. 自我進化：Skills 學習與反思

### 5.1 迴圈
```
採集(hooks) → 萃取候選 → 驗證/審查 → 上線(同步到各 agent) → 使用追蹤 → 反思修訂/淘汰
```
- **採集**：Stop / SessionEnd hook 把 transcript 指標放進 ~/.cce/learn/queue.jsonl；PostToolUse 中 tool=Skill 的事件記錄 skill 使用次數；也記錄使用者的糾正（例如「不對」「改回去」）作為負訊號。
- **萃取**（GUI 在閒置時或依排程自動跑，也可以手動按）：用 learner 模型讀 transcript，只萃取「非顯而易見、可重複、已經驗證成功」的流程；輸出候選 SKILL.md 加上證據（session id 和片段）。多數 session 預期應該什麼都不產出。
- **把關（可設定，兩種模式）**：
  - **review**：候選先放進 GUI 的「Skills 審核」佇列。你看證據、diff 和試跑結果後，按採用、修改或丟棄。
  - **always bypass**：候選通過基本門檻（≥ min_evidence 次出現，加上安全掃描）就直接上線。上線後一樣會被追蹤分數，表現差會被自動封存，也都可以回滾。
  - 修訂（反思產生的新版本）走同一個模式設定，也可以另外設定，例如「新 skill 要 review，修訂可以 bypass」。
- **上線**：正本放在 ~/.cce/skills/<name>/（SKILL.md、meta.json 和 history/），同步到 ~/.claude/skills/cce-*、~/.codex/skills/cce-*、opencode 和 agy 的目錄。Grok 已經會讀 Claude 的目錄，所以不另外寫入。
- **使用回饋**：MCP 工具 skill_feedback(name, helpful, note) 讓 agent 自己回報；再加上 hook 統計觸發次數、事後是否被使用者糾正。
- **反思**（GUI 排程自動跑，或手動按）：
  - 對有新使用紀錄的 skill，請模型比較成功和失敗的案例，提出修訂 diff，版本號 +1，舊版保留在 history。
  - 分數 = 有幫助次數 / 使用次數，並隨時間衰減；30 天沒用或分數低於門檻就**封存**（不刪除）。
  - 內容重疊的 skill 提議合併。
- **安全**：自動產生的 skill 禁止包含憑證、絕對路徑裡的使用者私密資料，以及破壞性指令；寫入前做規則掃描。每次變更都記錄在 skills/CHANGELOG.md，可以一鍵回滾。

---

## 5.5 根因引擎（Root-Cause Gate）：不只修表面

**目標**：agent 宣稱「找到問題／修好了」的時候，不讓它直接結束，而是強制它往下追到「為什麼會發生」和「為什麼沒被擋下」，並且找出同類問題。

### 機制
1. **觸發方式：手動加情境提醒（預設不強制攔截）**
   - **手動**：/cc-engine:rca、GUI 按鈕，或 agent 自己呼叫 MCP 的 rootcause_start。
   - **情境提醒**：hook 偵測到特定情境時，在 GUI 跳出提醒，並可以透過 hook 的 additionalContext 輕提示 agent，但**不阻擋**。觸發的情境有：
     - 任務是除錯或修 bug。
     - 同一個檔案或模組短期內第二次修。
     - 偵測到表面修補的寫法（見下方第 3 點）。
     - 與缺陷知識庫中的舊根因相似。
   - 提醒點下去，就會把根因流程注入那個 pane。
   - 可以選擇對某個專案開啟「強制模式」（Stop hook 攔截，最多攔 N 次），預設關閉。
2. **根因報告格式**（agent 必須填寫，透過 MCP 的 rootcause_submit 提交）：
   - 症狀 → 直接原因 → 機制（為什麼會產生錯誤的狀態）→ **為什麼有可能發生**（設計、型別、契約、流程上的缺口）→ **為什麼沒被擋下**（測試、型別、lint、review 的缺口）。
   - 證據：重現步驟、log、測試、程式碼位置。每一層都要有證據，不能只有推論；推論要標 [HYPOTHESIS]。
   - 同類掃描：搜尋整個 codebase 中相同模式的其他位置，列出清單。
   - 修法分級：symptom patch 或 root fix，加上防再發措施（回歸測試、型別或斷言、lint 規則）。
3. **表面修補偵測器**（看 diff，用啟發式規則）：
   - 新增 try/catch 後吞掉例外、到處加 null 或空值檢查、加 sleep 或 retry、針對特定 ID 或特定值寫特例、把測試註解掉或放寬 assertion、把錯誤訊息降級成 warning。
   - 命中時要求 agent 解釋：「為什麼這不是在掩蓋症狀」。
4. **跨模型質疑（Skeptic）**
   - 根因報告交給**另一個模型**擔任「根因稽核員」，也就是一個 1 到 2 席的迷你議會，席次有：反證者，負責找出這個根因解釋不了的現象；系統觀點，負責檢查是不是上游設計問題。
   - 判定不成立時，把質疑內容回饋給原本的 agent，讓它繼續追。
5. **深度等級**（可設定，預設要求到 L3）：
   - L0 症狀、L1 直接原因、L2 機制、L3 成因（為什麼可能發生，以及為什麼沒被擋下）、L4 系統性預防（同類全修，加上防護網）。
6. **防無限循環**：同一輪最多攔截 N 次（預設 2）。超過就放行，但在 GUI 標成「根因未確認」，讓人決定。使用者可以用 /cc-engine:skip-rca 或設定白名單略過。
7. **缺陷知識庫**：
   - 每份根因報告存到 ~/.cce/rootcause/，記錄缺陷類型、模組和根因標籤。
   - **再發偵測**：新的 bug 與舊的根因相似時，自動附上歷史資料，並提示「上次只修了表面嗎？」。
   - 重複出現的根因類型交給 Skills 引擎，產生「這個專案特有的除錯 skill」或 lint 規則建議。這是自我進化的主要燃料。

### GUI
Canvas 的「根因」分頁：
- 因果鏈圖（mermaid）。
- 每一層的證據與 [HYPOTHESIS] 標記。
- 同類問題清單（可以一鍵委派給其他 agent 批次修）。
- 稽核員的意見。

### MCP 工具
- rootcause_submit(report)：提交根因報告。
- rootcause_audit(task_id)：觸發跨模型稽核。
- defect_search(query)：查詢缺陷知識庫。
- sibling_scan(pattern)：掃描同類問題，可委派批次修復。

---

## 6. 帳號登入狀態管理（多帳號先不做）
- Agents 面板顯示每個 agent 的狀態：是否已安裝（版本）、是否登入（狀態指令或憑證檔是否存在，**不讀取內容**）、目前模型，以及 MCP、hooks、skills 是否已安裝。
- 「登入」按鈕開一個 pane 跑：claude auth login、codex login、opencode auth login、grok login、agy（待確認）。
- 同時登入多個平台：每家各自的設定目錄天生互相獨立，所以只要顯示和監控即可，憑證失效時通知。
- 預留 profile 機制：在 env overlay 設定 CLAUDE_CONFIG_DIR、CODEX_HOME、GROK_HOME、XDG_*，未來接多帳號時用。寫入憑證前要持有 agent 自己的鎖（借用 claude-swap 的做法）。
- 額度顯示：用 claude-fuel 的概念，從 transcript 算 token 消耗速度並顯示「還能撐多久」，排在 M5。

---

## 7. 安裝整合（GUI 內）
- 在 Agents 面板，每個 agent 都有「安裝整合／移除整合」按鈕。
- 按下後先顯示**預覽 diff**，列出要改哪些檔案、改什麼；確認之後先把原檔備份到 ~/.cce/backup/<ts>/，再寫入。移除時會還原。
- 會修改的內容：
  - 各家的 mcp add cc-engine -- <exe 絕對路徑> mcp。
  - Claude settings.json 的 hooks（合併寫入，不覆蓋原有設定）。
  - ~/.grok/hooks/cc-engine.json。
  - ~/.codex/hooks.json。
  - ~/.config/opencode/plugins/cc-engine/。
  - skills 同步。
- 執行檔換位置時（例如更新後），自動偵測並修正上面寫入的路徑。

---

## 8. 目錄與設定
```
cc-engine/
  main.go       # 單一入口：無參數 → GUI；mcp / hook → 轉接口
  internal/
    agents/     # 註冊表、偵測、無頭 runner、輸出解析器
    session/    # app 內的 pane/PTY 管理（terminal plugin）
    ipc/        # 轉接口 ↔ GUI（named pipe）、GUI 自動啟動、inbox
    mcp/        # stdio MCP server
    hooks/      # 各家 payload 正規化
    tasks/      # 委派
    council/    # 議會引擎
    providers/  # 只有 cli:*（claude/codex/opencode/grok/agy 無頭模式）
    skills/     # 學習/反思/同步
    store/      # ~/.cce 檔案儲存（JSONL + JSON；之後視需要換 SQLite）
  app/canvas/   # 嵌入式前端（vendor JS）
  docs/
~/.cce/config.toml  tasks/  council/  skills/  learn/  backup/  logs/
```

```toml
# ~/.cce/config.toml 範例
[agents.claude]   cmd = "claude"   headless = ["-p","{prompt}","--output-format","stream-json","--verbose"]
[agents.grok]     cmd = "grok"     headless = ["-p","{prompt}","--output-format","streaming-json"]
[agents.agy]      cmd = "agy"      headless = ["-p","{prompt}","--output-format","stream-json"]
# 只走 CLI，沒有任何 API key 欄位
[council]
chair = "claude:opus"
default_seat_model = ["claude:sonnet","codex:default","grok:default"]
rounds = 3
deadlock_rounds = 2
max_parallel = 4
token_budget = 400000
late_entry_tags = ["art","copy","brand"]
[skills]
learner = "claude:sonnet"
promotion = "review"      # "review" | "bypass"
revision  = "review"      # 修訂版本的上線模式，可以跟新 skill 分開設定
min_evidence = 2
archive_after_days = 30
```

---

## 9. 里程碑
| M | 內容 | 驗收 |
|---|---|---|
| **M0** | 技術驗證：MyGo 視窗裡放 Split(WebView + libghostty 終端) 跑 claude；Canvas 用 marked + mermaid 渲染一段 md | 截圖可見；能在終端輸入、Canvas 能渲染 mermaid |
| **M1** | 轉接口（mcp/hook）+ named pipe + GUI 自動啟動；MCP 工具：canvas_show、delegate（headless）、task_wait；Agents 面板（登入狀態、安裝整合預覽） | 從 Claude 裡呼叫 delegate 給 grok 並取回結果；GUI 沒開時會自動打開；Canvas 收到推送 |
| **M2** | hooks 回報狀態；visible 委派；transcript 追蹤；inbox 補讀 | 側欄狀態燈正確；GUI 關閉期間的事件在重開後補上 |
| **M2.5** | 根因引擎：手動觸發 + 情境提醒 + rootcause_submit + 表面修補偵測 + 跨模型稽核 + 缺陷知識庫 | 修 bug 時只加 null check 會跳提醒；手動觸發後產出因果鏈；稽核員能退回 |
| **M3** | 議會引擎 + MCP + GUI 面板（席次編輯、收斂圖、草案 diff） | 任一 agent 呼叫 council 跑完 3 輪；major 數量曲線可見；膠著時會導入新席次 |
| **M4** | Skills：採集、萃取、把關、同步、反思、封存 | 跑完數個 session 後產生候選；採用後各 agent 看得到；能回滾 |
| **M5** | 打磨：額度顯示、draft_wait、父子任務樹、OpenCode 外掛、agy 外掛研究、打包（mygo build 產生安裝檔） | |

---

## 10. 已決定事項（2026-12-02）
| 項目 | 決定 |
|---|---|
| 名稱 / module | cc-engine / github.com/patyhank/cc-engine（private repo），單一執行檔 cc-engine.exe |
| 授權 | All Rights Reserved |
| 程序模型 | **無常駐程序、無 CLI 模式**；執行就是開 GUI；mcp/hook 只是給 agent 用的轉接口，需要時會自動啟動 GUI |
| 議會席次 | 自動建立、不需確認；視覺化要做好（見 4.4） |
| 模型呼叫 | 只走各家 CLI，不使用 API key |
| Grok 讀 Claude 設定 | 先不處理（不常用） |
| 根因檢查 | 手動觸發，加上特定情境提醒；強制攔截為選用、預設關閉 |
| Skills 上線 | 可設定：review（人工審核佇列）或 always bypass；新 skill 和修訂可以分開設定 |
