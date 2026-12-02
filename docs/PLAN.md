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

## 1.5 功能邊界：核心 vs 擴充（Extensions）

**原則**：核心只負責「讓多個 agent 跑起來、互相委派、看得到結果」。其餘的審查、分析、學習都做成擴充，可以個別停用。

### 核心（Core）
| 模組 | 職責 |
|---|---|
| Session Host | 分頁（Windows Terminal 式）、終端機（libghostty）、啟動 agent、**isolated worktree** |
| Output | 把各 agent 的 transcript/事件統一成「輸出」並渲染：markdown、工具呼叫、委派卡片 |
| Artifacts（成品） | 右側面板，管理成品的版本、預覽/原始碼/diff、留言回饋給 agent（見 1.6） |
| Bridge | MCP 轉接口、hooks 轉接口、事件匯流排 |
| Delegation | agent 之間互相委派、任務樹、等待與回報 |
| Agents | 註冊表、登入狀態、安裝整合 |
| Extension Host | 載入擴充、命令面板、設定、快捷鍵 |

### 擴充（內建，可以停用；以後也開放第三方）
| 擴充 | 貢獻的東西 |
|---|---|
| **council**（議會） | MCP 工具 council_*；命令「開議會」；議會分頁；成品類型「議會結果」 |
| **rootcause**（根因） | 命令「追根因」；輸出區的提醒橫條；成品類型「根因報告」；MCP 工具 rootcause_* |
| **skills**（自我進化） | hook 訂閱（採集）；Skills 分頁；排程的萃取與反思 |
| **design**（設計） | 成品類型「設計畫布」（多 artboard、可互動預覽、留言）；MCP 工具 design_* |
| 之後 | usage（額度顯示）、swarm 式的平行模式等 |

### Extension API（擴充能做的事）
- **貢獻點（Contributes）**：
  - commands（命令面板、快捷鍵）
  - mcpTools（自動加上 ext.<名稱>. 命名空間）
  - hookSubscriptions（訂閱 hook 事件）
  - artifactKinds（成品類型，附網頁渲染器）
  - panels（右側面板的 view）
  - tabs（整頁分頁）
  - outputDecorators（例如輸出區的提醒橫條）
  - statusBarItems（狀態列項目）
  - settings schema（設定欄位）
- **Host API（核心提供給擴充用的介面）**：
  - agents.runHeadless（只走 CLI）
  - sessions.list / send
  - tasks.delegate / wait
  - artifacts.create / update
  - ui.notify / confirm
  - storage（每個擴充有自己的 ~/.cce/ext/<名稱>/）
  - events.subscribe
- **形式**：
  - 內建擴充是 Go package（ext/council、ext/rootcause…），**只能透過同一套 API** 存取核心，不准直接 import 核心內部，靠 lint 規則擋。
  - 外部擴充是一個執行檔加 cce-extension.json manifest，用 stdio JSON-RPC 溝通（不是 ACP），排在 M5 之後。
- 擴充管理頁：列出每個擴充貢獻了哪些東西，可以啟用/停用，並看它的權限（例如會不會呼叫模型、會不會寫入專案檔案）。

## 1.5.1 專案與資料夾
- **一個 app 就夠**：單一執行個體，同時開多個**專案**。**一個專案可以有多個資料夾**（例如 api、web、docs 三個 repo）。
- **歸屬**：
  - 分頁屬於「專案 + 其中一個資料夾」。
  - 任務、worktree、成品都屬於某個專案；worktree 以那個資料夾（git repo）為基底。
- **agent 看得到整個專案**：啟動 agent 時，同專案的其他資料夾會用 claude --add-dir 等方式一起帶入，跨 repo 的工作不用另外設定。
- **標題列**：
  - 分頁依專案分組，每組前面有專案標籤。
  - 有專案切換器。新 session 時選「專案 → 資料夾」。
  - 專案設定可以新增或移除資料夾。
- **右側面板**（任務、成品）預設只顯示目前專案的內容，可以切成「全部」。
- **想分開視窗時**：可以把某個專案拖成新視窗，仍在同一個程序裡。
- **跨專案委派**：委派時可以指定別的專案或資料夾，交接包照樣帶過去。
- 專案存在 ~/.cce/projects.json。

## 1.6 成品（Artifacts）
- **是什麼**：agent 產出的、需要被「看、改、回饋」的東西，例如文件、HTML 頁面、設計畫布、圖表、議會結果、根因報告、計畫。
- **怎麼產生**：
  - agent 透過 MCP 呼叫 artifact_create / artifact_update（核心工具）。
  - 擴充產生（例如議會結束後自動產生「議會結果」）。
  - 從輸出區把某段內容「釘成成品」。
- **右側面板**：
  - 上方是成品列表，可以切換。
  - 每個成品有版本歷史（v1…vN）。
  - 檢視模式：預覽 / 原始碼 / 與上一版的 diff。
  - 動作：留言（選取一段或一塊區域）→「送回 agent」，讓 agent 依留言改出新版本；另外可以在獨立視窗開啟、匯出（md / html / png / pdf）。
- **儲存**：
  - 成品存在 ~/.cce/artifacts/<id>/v<N>/。
  - 想要放進 repo 的成品，可以「存到專案」，寫入指定路徑。
- **design 擴充**：成品類型「設計畫布」，概念類似 Claude Design。
  - 多個 artboard 排在可縮放的畫布上。
  - 可互動預覽。
  - 可以對單一元素留言。
  - agent 用 design_* 工具新增或修改 artboard。

## 1.7 Isolated worktree
- **建立時機**：新 session 或委派時，可以選「新的 isolated worktree」，由核心統一用 git worktree 建立。不依賴各家 agent 自己的 --worktree 參數，所以所有 agent 行為一致。
  - **以任務命名，不以 agent 命名**：分支例如 fix/concurrent-logout、refactor/auth-session，依任務標題自動產生，也可以改。位置在 ~/.cce/wt/<repo>/<名稱>，基底預設為目前 HEAD。
  - **任務是主體，agent 可以替換**：同一個任務和 worktree 可以換別的 agent 接手，交接包會帶上 context。分頁標題也是「任務 · agent」，任務名稱在前。
  - 準備步驟可以設定：要複製的檔案（例如 .env.local）、setup 指令（例如 go mod download）、要不要帶入目前未提交的變更。
- **顯示**：分頁標題有 worktree 圖示；狀態列顯示分支、領先/落後的 commit 數、變更檔案數。
- **合併（Land）**：
  1. 預覽和基底分支的 diff，並跑設定好的檢查（測試）。
  2. 衝突預檢，用 git merge-tree 先試合，不動工作目錄。
  3. 選擇策略：squash / merge / rebase / 用 gh 開 PR。
  4. 合併後可以選擇移除 worktree 和分支。
- **平行委派**：多個子任務會改到同一批檔案時，**預設讓每個子任務各自用一個 worktree**，並在任務樹上提示「可能衝突」。
- **安全**：
  - 有未提交變更的 worktree，一定要確認才能刪除。
  - 任務頁列出過期的 worktree，可以一鍵清理。
  - Windows 路徑長度：名稱自動縮短。

## 1.8 操作 UI 與風格
- **風格：Windows Terminal 式的 efficiency**
  - 分頁放在標題列，每個 session 一個分頁；分頁上的圓圈顯示進度（支援 OSC 9;4），黃點代表等你處理。
  - 預設暗色，字型用 Segoe UI Variable 加 Cascadia Mono，圓角 4px。
  - 版面密度高（每列 28–32px），快捷鍵提示放在顯眼處。
- **版面**：
  - **中間上方是輸出**（渲染過的 transcript）。
  - **中間下方是輸入**（真正的 agent 終端機，可以拉高或全螢幕）。
  - **右側是成品**（Artifacts）面板，以及核心或擴充的 view（任務、議會、根因）。
  - 最下面是狀態列。
- **操作入口**：
  - 命令面板（Ctrl+Shift+P）。
  - 新 session 對話框（Ctrl+Shift+T，可選 isolated worktree）。
  - 委派（Ctrl+Shift+D）。
  - 授權請求：輸入區上方的列，Ctrl+Enter 允許、Esc 拒絕；Alt+J 跳到下一個待授權。
  - 合併 worktree 的對話框。
  - 擴充自己的命令，例如 Ctrl+Shift+K 開議會、Ctrl+Shift+R 追根因。
- **輸入區就是原生 PTY**：
  - 輸入一律是 agent 自己的 TUI 輸入框，跑在 libghostty 終端機裡。**cc-engine 不另做輸入框，也不取代原生輸入**。
  - 輸入區可以拖拉調高（Ctrl+Shift+↑ 放大）。
  - 補充內容可以透過三個管道：交接卡片、任務的追加指示、直接在原生輸入框打字。
  - 所有強化都經由 PTY 本身做：貼上攔截、OSC 訊號、hooks。
- **貼圖片**：
  - Ctrl+V 或拖放都可以。圖片存到 ~/.cce/attachments/<session>/，再依各 agent 的方式帶入：
    - Claude 和 Grok 帶入路徑。
    - codex 用 -i。
    - opencode 用 -f。
  - 終端機的 OnPaste 會攔下剪貼簿圖片：agent 原生就支援貼圖的（例如 Claude Code 的 [Image #N]），直接交給它；不支援的就存檔，再把路徑貼進原生輸入框。
  - 交接卡片和追加指示也都可以貼圖。
- **送出對象選擇器**：所有「交給 agent」的動作都是 split button，主按鈕照上次的選擇送出，旁邊的 ▾（Alt+↓）可以改選。適用於送回、請某 agent 根治、批次委派、試跑 skill、議會定案送回。
  - 送到哪裡：送到現有 session，或開新 session。
  - 開新 session 時可以選 agent 和模型，模型清單讀自各家 CLI 的 models 指令。
  - **可以勾選多個**，平行送出並比較結果；每個各自開一個 worktree。
  - 選項：開新 worktree、背景執行、附上成品與留言。
  - 每個動作各自記住上次的選擇。

---

## 2. 互相委派（不使用 ACP）

### 2.1 三種管道
| 管道 | 用途 | 實作 |
|---|---|---|
| **MCP 工具**（主要） | 任何 agent 都能呼叫 delegate / council / skills | cc-engine.exe mcp（轉接口），stdio JSON-RPC 自己寫（只需要 initialize、tools/list、tools/call），透過各家 mcp add 註冊 |
| **Hooks / Mods**（觀測＋狀態） | 回報狀態、擷取最後回覆、記錄 skill 使用、注入上下文 | cc-engine.exe hook <agent> <event>（轉接口），從 stdin 讀 JSON 後轉給 GUI；OpenCode 用一支 JS 外掛 spawn 它 |
| **終端注入** | 把任務丟給「看得見的」互動 agent | app 對該 pane 的 PTY 做 Send/Paste（使用者正在打字時先排隊） |

### 2.1.5 委派的順序：agent 發起，帶 context 交接
1. 使用者在輸入區打字。
2. agent 偵測到問題，判斷該分出去。它呼叫 MCP 的 delegate，附上**交接包**：
   - 任務、完成條件
   - 對話摘要
   - 相關檔案或行號範圍、log 片段
   - 成品
   - 建議的對象和模型、是否開 worktree
3. 輸出區出現**交接卡片**。預設倒數幾秒後送出（可以設定）；**使用者一開始補充，倒數就暫停**。
   - 補充可以是文字或圖片。
   - 可以改對象和模型（分割按鈕）。
   - 可以選「我自己來」或取消。
4. 送出後，子任務在任務樹上追蹤。之後隨時可以對它**追加指示**：
   - 預設排入佇列，等 agent 閒置時才送出（借用 herdr 的 draft_wait）。
   - 也可以「立即插話」。
   - 背景任務用各家的 resume 接續原本的 session：claude -r、codex exec resume、opencode -s、grok -r。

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

## 7. 零侵入整合（不感染原生 CLI 設定）
- **原則**：cc-engine **不修改** ~/.claude、~/.codex、~/.grok、~/.gemini、~/.config/opencode 的任何檔案。
  - 整合只存在於 cc-engine 啟動的 session，做法是透過啟動參數、環境變數或臨時檔注入。
  - 使用者在一般終端機直接打 claude、codex，行為完全不變。
- **各家注入方式**（2026-12-02 依本機 --help 確認）：

| Agent | MCP | Hooks | Skills | 狀態 |
|---|---|---|---|---|
| Claude Code | --mcp-config <tmp.json>（可加 --strict-mcp-config） | --settings <tmp.json> | --plugin-dir <cce plugin> | 已確認 |
| Codex | -c mcp_servers.cc-engine.* | 待確認能不能用 -c 覆寫 | 待確認 | 部分 |
| OpenCode | OPENCODE_CONFIG_CONTENT | 同一份設定裡的 plugin | 同左 | 已確認 env 存在 |
| Antigravity | 啟動時備份並合併寫入、關閉時還原（使用者同意的例外）：只在 ~/.gemini/config/mcp_config.json 加一筆 cc-engine，多 session 共用並計數，最後一個關閉才移除，崩潰時由啟動復原 | 不注入（agy 只有 plugin hooks；退路是輸出靜默判斷 idle） | 待確認 | 已實作（例外） |
| Grok Build | 沒有 session 層級的參數 → 隔離的 GROK_HOME 覆蓋層（auth 用連結，不複製） | 同左 | 同左 | 待驗證 |

- **唯一例外：Antigravity（agy）**。agy 的 --settings 不接受 MCP／hooks 欄位，也沒有 session 層級機制，使用者已同意此例外：session 開啟時備份 ~/.gemini/config/mcp_config.json（完整備份在 ~/.cce/backup/agy/<時間>/），只合併加入 cc-engine 一筆，關閉時只移除自己那筆（使用者期間的其他修改保留）；日誌在 ~/.cce/run/agy-overlay.json，GUI 啟動時若沒有存活 session 就復原。細節見 internal/agents/agy.md。
- Settings > Agents 面板的 agy 列要標示「MCP 以暫時修改設定檔方式提供（關閉時還原）」，且不顯示 hooks 已安裝；若還原出現警告（設定檔被改動而無法判斷），要通知使用者並指出備份位置。
- 臨時檔放在 ~/.cce/run/<session>/，session 結束就刪除。
- **全域安裝是選用功能，預設關閉**：只有使用者想讓 cc-engine 以外的 agent 也用 MCP 時才開。開啟時寫入前先預覽 diff、先備份，並可以還原。
- skills 同步也改成：預設只透過注入載入，不寫入各家的 skills 目錄。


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
| 功能邊界 | 核心：Session/Output/Artifacts/Bridge/Delegation/Agents/Extension Host；擴充：council、rootcause、skills、design |
| 版面 | 中間上方是輸出、下方是輸入（終端機），右側是成品；Windows Terminal 式的 efficiency 風格 |
| Worktree | 核心功能，新 session 和委派都可以選 isolated worktree，附合併流程 |
| 整合方式 | **零侵入**：不修改各家 CLI 的全域設定，只在 cc-engine 啟動的 session 注入；全域安裝為選用、預設關閉 |
| 委派流程 | 使用者打字 → agent 偵測到問題 → 帶 context 的交接卡片（可補充文字和圖片）→ 子任務；之後可追加指示（排隊或插話） |
| 輸入 | Claude Code、Codex：原生 PTY（agent 自己的 TUI 輸入框）。agy、opencode、grok：全部改走 ACP（含互動分頁），由 cc-engine 渲染對話並提供統一風格、模擬終端機外觀的輸入框（2026-12-02 決定，取代先前「不用 ACP」）|
| 命名 | worktree、分支、分頁都以任務命名；agent 只是目前在做這個任務的人，可以替換 |
| 專案 | 單一 app 同時開多個專案，每個專案可含多個資料夾；分頁、任務、worktree、成品依專案歸屬，agent 啟動時帶入同專案其他資料夾 |
| Skills 上線 | 可設定：review（人工審核佇列）或 always bypass；新 skill 和修訂可以分開設定 |


### 7.x MCP 統一管理（2026-12-02 決定）
- cc-engine 自己管理 MCP server 清單：~/.cce/mcp.json（明文，與各 agent 原生設定相同；檔案權限僅限使用者）。
- 匯入：唯讀讀取 ~/.claude.json 與專案 .mcp.json 的 mcpServers、~/.codex/config.toml 的 [mcp_servers.*]、opencode 設定的 mcp、agy ~/.gemini/config/mcp_config.json、grok 設定；只讀 MCP 區段，不讀憑證檔，不改原檔。
- 預設啟用給所有 agent；每個 server 可開關、限定 agent、限定專案。
- 注入一律 per-session：claude --mcp-config、codex -c mcp_servers.*、opencode OPENCODE_CONFIG_CONTENT、ACP session/new mcpServers（agy/opencode/grok）；與 cc-engine 自己的 MCP 合併。
- 各 session 顯示掛載的 MCP 與連線狀態。
