// Package rootcause is the root-cause analysis extension (manual trigger +
// contextual reminders). Imports only pkg/extapi and pkg/model.
//
// OWNER: agent "rootcause-skills". See docs/PLAN.md §5.5.
//
// Behaviour summary:
//   - Manual: command "rootcause.start" injects the RCA flow into the focused
//     session; MCP tools rootcause_analyze / rootcause_record / rootcause_search.
//   - Reminders: PostToolUse/Stop hooks accumulate the session's edits, run the
//     surface-patch detector and add a notice via Host.UI().Decorate. Reminder
//     only; "enforce" (default off) additionally queues a nudge into the
//     session, at most maxBlocks times per turn.
//   - Defect knowledge base (defects.jsonl in Storage) with BM25 search.
//   - Cross-model skeptic through Agents().Complete with a different model.
package rootcause

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ExtID is the extension id.
const ExtID = "ext.rootcause"

// PanelID is the right-panel view id (panel.html?view=ext:rootcause).
const PanelID = "rootcause"

// Settings are the user-editable settings (JSON keys match the schema).
type Settings struct {
	MinDepth         int      `json:"minDepth"`         // required depth 0..4, default 3
	Reminders        bool     `json:"reminders"`        // contextual reminders, default true
	Enforce          bool     `json:"enforce"`          // nudge the agent instead of only reminding, default false
	MaxBlocks        int      `json:"maxBlocks"`        // max nudges per turn, default 2
	Skeptic          bool     `json:"skeptic"`          // run the cross-model skeptic in analyze, default true
	SkepticModel     string   `json:"skepticModel"`     // "agent:model"; empty = auto-pick a different model
	SurfaceThreshold int      `json:"surfaceThreshold"` // detector score threshold, default 3
	SkipPaths        []string `json:"skipPaths"`        // substrings; edits to matching files are ignored
}

// DefaultSettings returns the defaults.
func DefaultSettings() Settings {
	return Settings{MinDepth: 3, Reminders: true, MaxBlocks: 2, Skeptic: true, SurfaceThreshold: DefaultSurfaceThreshold}
}

const settingsSchema = `{"type":"object","properties":{
"minDepth":{"type":"integer","minimum":0,"maximum":4,"default":3,"title":"要求的根因深度 (L0-L4)"},
"reminders":{"type":"boolean","default":true,"title":"偵測到表面修補時提醒"},
"enforce":{"type":"boolean","default":false,"title":"強制模式（提醒後要求 agent 補根因）"},
"maxBlocks":{"type":"integer","minimum":0,"default":2,"title":"同一輪最多要求次數"},
"skeptic":{"type":"boolean","default":true,"title":"分析時由另一個模型質疑"},
"skepticModel":{"type":"string","default":"","title":"質疑者模型 (agent:model，空白為自動)"},
"surfaceThreshold":{"type":"integer","minimum":1,"default":3,"title":"表面修補分數門檻"},
"skipPaths":{"type":"array","items":{"type":"string"},"title":"略過的路徑片段"}}}`

// Reminder is a notice shown to the user, kept for the panel.
type Reminder struct {
	Time     time.Time `json:"time"`
	Session  model.ID  `json:"session"`
	Reason   string    `json:"reason"`
	Text     string    `json:"text"`
	Findings []Finding `json:"findings,omitempty"`
	// Added for the actionable reminder cards (all optional: older reminders.json has none).
	ID        model.ID `json:"id,omitempty"`
	Defect    model.ID `json:"defect,omitempty"`   // linked knowledge-base record
	Question  string   `json:"question,omitempty"` // the short question shown on the card
	Dismissed bool     `json:"dismissed,omitempty"`
	Project   model.ID `json:"project,omitempty"` // owning project (the panel's 目前專案 filter)
	Task      model.ID `json:"task,omitempty"`    // delegated task proposed from this reminder
	Sent      bool     `json:"sent,omitempty"`    // a prompt was injected back into the session
	// SessionTitle is filled in when the panel asks for state; it is never stored.
	SessionTitle string `json:"sessionTitle,omitempty"`
}

type fileChange struct {
	path string
	diff string
}

type sessState struct {
	changes   []fileChange
	size      int
	lastDiff  string // diff of the previous finished turn (for analyze)
	reminded  map[string]bool
	blocks    int
	skipped   bool
	debugging bool
	prompt    string
	fileTurns map[string]int
	turnRem   model.ID          // surface-patch reminder already shown this turn; later hits update it
	mentioned map[model.ID]bool // old defects already raised in this session
}

// Ext is the root-cause extension.
type Ext struct {
	mu       sync.Mutex
	host     extapi.Host
	kb       *KB
	set      Settings
	sessions map[model.ID]*sessState
	recent   []Reminder
	remLoad  bool
	now      func() time.Time

	runs       []*Run // live and finished analyses (runs.json)
	runsLoaded bool
	runsSaved  time.Time
}

// New returns the extension.
func New() *Ext {
	return &Ext{sessions: map[model.ID]*sessState{}, now: time.Now, set: DefaultSettings()}
}

var _ extapi.Extension = (*Ext)(nil)
var _ extapi.HookHandler = (*Ext)(nil)

// Manifest implements extapi.Extension.
func (e *Ext) Manifest() extapi.Manifest {
	return extapi.Manifest{
		ID: ExtID, Name: "根因引擎", Version: "0.1.0", Builtin: true,
		Description: "不只修表面：深度階梯、表面修補偵測、跨模型質疑與缺陷知識庫",
		Permissions: []extapi.Permission{extapi.PermCallModels, extapi.PermWriteProject}, // WriteProject: nudges are typed into the session
		Contributes: extapi.Contributes{
			Commands: []extapi.Command{
				{ID: "rootcause.start", Title: "根因分析：對目前工作階段開始", Run: e.cmdStart},
				{ID: "rootcause.skip", Title: "根因分析：本工作階段略過提醒", Run: e.cmdSkip},
			},
			MCPTools: e.tools(),
			Hooks:    []string{"UserPromptSubmit", "PostToolUse", "Stop", "SessionEnd"},
			Panels: []extapi.Panel{{ID: PanelID, Title: "根因", Icon: "search",
				Assets: panelAssets(), Entry: "index.html"}},
			StatusItems: []extapi.StatusItem{{ID: "rootcause", Title: "根因"}},
			Settings:    json.RawMessage(settingsSchema),
		},
	}
}

// Activate implements extapi.Extension.
func (e *Ext) Activate(ctx context.Context, h extapi.Host) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.host = h
	e.kb = OpenKB(h.Storage())
	e.loadSettings()
	e.loadRunsLocked()
	e.loadRemindersLocked()
	return nil
}

// Deactivate implements extapi.Extension.
func (e *Ext) Deactivate() error { return nil }

func (e *Ext) loadSettings() {
	s := DefaultSettings()
	if e.host != nil {
		_ = e.host.Settings(&s)
	}
	if s.SurfaceThreshold <= 0 {
		s.SurfaceThreshold = DefaultSurfaceThreshold
	}
	if s.MinDepth < 0 || s.MinDepth > 4 {
		s.MinDepth = 3
	}
	e.set = s
}

func (e *Ext) settings() Settings {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loadSettings()
	return e.set
}

func (e *Ext) state(id model.ID) *sessState {
	s := e.sessions[id]
	if s == nil {
		s = &sessState{reminded: map[string]bool{}, fileTurns: map[string]int{}, mentioned: map[model.ID]bool{}}
		e.sessions[id] = s
	}
	return s
}

// ---------------------------------------------------------------- commands

// RCAPrompt is the text injected into a session by "rootcause.start".
const RCAPrompt = rcaPromptHead + `，逐層追查：
L0 症狀 → L1 直接原因 → L2 機制（為什麼會產生錯誤的狀態）→ L3 成因（為什麼可能發生、為什麼沒被測試/型別/lint/review 擋下）→ L4 系統性預防（同類問題全修，加上回歸測試或防護）。
每找到一層，就立刻呼叫 MCP 工具 rootcause_progress {layer:"L0".."L4", text, evidence:[], hypothesis} 回報，讓使用者即時看到進度。
每一層都要有證據（重現、log、程式碼位置）放進 evidence；只是推論的請標 [HYPOTHESIS]（或 hypothesis:true）。
也請說明：為什麼這次的修改不是在掩蓋症狀？並搜尋整個 codebase 中相同模式的其他位置。
五層都完成後，呼叫 rootcause_analyze 提交完整報告；最後呼叫 rootcause_record 存進缺陷知識庫。`

const rcaPromptHead = "請先不要結束，對剛剛的問題做根因分析"

func (e *Ext) cmdStart(ctx context.Context, h extapi.Host, c extapi.CommandContext) error {
	if c.Session == "" {
		return fmt.Errorf("沒有選取的工作階段")
	}
	run := e.BeginRun(c.Session)
	if err := h.Sessions().Send(c.Session, RCAPrompt, false); err != nil {
		e.CancelRun(run.ID, "送出失敗："+err.Error())
		return err
	}
	return nil
}

func (e *Ext) cmdSkip(ctx context.Context, h extapi.Host, c extapi.CommandContext) error {
	if c.Session == "" {
		return fmt.Errorf("沒有選取的工作階段")
	}
	e.mu.Lock()
	e.state(c.Session).skipped = true
	e.mu.Unlock()
	h.UI().Notify(model.Notification{Level: "info", Text: "本工作階段已略過根因提醒"})
	return nil
}

// ---------------------------------------------------------------- hooks

var editTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true,
	"apply_patch": true, "edit": true, "write": true, "patch": true, "str_replace_editor": true}

// OnHook implements extapi.HookHandler.
func (e *Ext) OnHook(ctx context.Context, h extapi.Host, ev model.HookEvent, session model.ID) {
	set := e.settings()
	switch ev.Name {
	case "UserPromptSubmit":
		e.mu.Lock()
		s := e.state(session)
		s.turnRem = ""
		if !isRCAPrompt(ev.Prompt) { // our own injected prompt is not the symptom
			// Per turn: "commit and push" after a bug fix is not another bug report.
			s.prompt = ev.Prompt
			s.debugging = looksLikeDebugging(ev.Prompt)
		}
		e.mu.Unlock()
	case "PostToolUse":
		e.noteActivity(session, ev)
		if !editTools[ev.Tool] {
			return
		}
		path, diff := diffFromTool(ev.Tool, ev.Raw)
		if diff == "" || skipped(set.SkipPaths, path) {
			return
		}
		e.mu.Lock()
		s := e.state(session)
		if s.size < 512<<10 {
			s.changes = append(s.changes, fileChange{path, diff})
			s.size += len(diff)
		}
		skip := s.skipped
		all := joinChanges(s.changes)
		e.mu.Unlock()
		if skip || !set.Reminders {
			return
		}
		if d := Detect(all, set.SurfaceThreshold); d.Surface {
			e.remind(h, session, "surface_patch", d, "", "")
		}
	case "Stop":
		e.onStop(ctx, h, ev, session, set)
	case "SessionEnd":
		e.endSession(session)
		e.mu.Lock()
		delete(e.sessions, session)
		e.mu.Unlock()
	}
}

func (e *Ext) onStop(ctx context.Context, h extapi.Host, ev model.HookEvent, session model.ID, set Settings) {
	e.mu.Lock()
	s := e.state(session)
	all := joinChanges(s.changes)
	changed := map[string]bool{}
	for _, c := range s.changes {
		changed[c.path] = true
	}
	repeated := ""
	for p := range changed {
		s.fileTurns[p]++
		if s.fileTurns[p] >= 2 && repeated == "" {
			repeated = p
		}
	}
	debugging, skip, prompt := s.debugging, s.skipped, s.prompt
	if all != "" {
		s.lastDiff = all
	}
	s.changes, s.size = nil, 0
	e.mu.Unlock()
	defer func() { e.mu.Lock(); e.state(session).turnRem = ""; e.mu.Unlock() }()
	if skip || !set.Reminders {
		return
	}
	d := Detect(all, set.SurfaceThreshold)
	extra, defID := "", model.ID("")
	if debugging && repeated != "" {
		extra = "同一個檔案（" + repeated + "）短時間內第二次修改，上一次可能只修到表面。"
	}
	// Recurrence against the knowledge base.
	if debugging && e.kb != nil {
		// Only the user's description of the problem is the symptom: the agent's
		// final message is long and shares common words with almost anything.
		var hit *Defect
		// Never compare across projects; with no known project, compare with nothing.
		proj := e.projectOf("", session, nil)
		var hits []Hit
		if proj != "" {
			hits = e.filterHits(scopeFilter{Project: proj}, e.kb.Search(prompt, 20))
		}
		e.mu.Lock()
		seen := e.state(session).mentioned
		e.mu.Unlock()
		for _, h := range hits {
			// Not the defect this session itself recorded, and each old case once per session.
			if h.Defect.Session == session || h.Defect.Archived || seen[h.Defect.ID] {
				continue
			}
			if h.Matched >= 3 && h.Score >= 4 && similarSymptom(prompt, h.Defect) {
				hit = &h.Defect
				break
			}
		}
		if hit != nil {
			dd := *hit
			defID = dd.ID
			e.mu.Lock()
			e.state(session).mentioned[dd.ID] = true
			e.mu.Unlock()
			extra += fmt.Sprintf(" 與缺陷知識庫中的舊案例相似：「%s」（根因：%s）。上次只修了表面嗎？", clip(dd.Symptom, 60), clip(dd.Cause, 60))
		}
	}
	switch {
	case d.Surface:
		e.remind(h, session, "surface_patch", d, extra, defID)
	case extra != "":
		e.remind(h, session, "recurrence", d, extra, defID)
	}
	if set.Enforce && (d.Surface || extra != "") {
		if blocked, reason := e.nudge(session, set); blocked {
			_ = h.Sessions().Send(session, reason, true)
		}
	}
}

// StopDecision reports whether enforce mode wants the Stop hook to block, and
// the reason text for the agent. The hook bridge may call it directly to turn
// it into a block decision (counted against maxBlocks like nudges).
func (e *Ext) StopDecision(session model.ID) (block bool, reason string) {
	set := e.settings()
	if !set.Enforce {
		return false, ""
	}
	e.mu.Lock()
	s := e.state(session)
	all := joinChanges(s.changes)
	e.mu.Unlock()
	if !Detect(all, set.SurfaceThreshold).Surface {
		return false, ""
	}
	return e.nudge(session, set)
}

func (e *Ext) nudge(session model.ID, set Settings) (bool, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.state(session)
	if s.blocks >= set.MaxBlocks {
		if s.blocks == set.MaxBlocks {
			s.blocks++
			if e.host != nil {
				e.host.UI().Notify(model.Notification{Level: "warn", Text: "根因未確認：已達提醒上限，放行此輪"})
			}
		}
		return false, ""
	}
	s.blocks++
	return true, "這次修改看起來像表面修補。請說明「為什麼這不是在掩蓋症狀」，並用 rootcause_analyze 追到 L" + fmt.Sprint(set.MinDepth) + "。"
}

func (e *Ext) remind(h extapi.Host, session model.ID, reason string, d Detection, extra string, defect model.ID) {
	sig := reason + "\n" + d.signature() + "\n" + extra
	e.mu.Lock()
	s := e.state(session)
	if s.reminded[sig] {
		e.mu.Unlock()
		return
	}
	s.reminded[sig] = true
	prev := s.turnRem
	e.mu.Unlock()

	var sb strings.Builder
	sb.WriteString("**根因提醒**　")
	if d.Surface {
		sb.WriteString("這次修改看起來像表面修補：" + d.Summary() + "。請說明「為什麼這不是在掩蓋症狀」，或執行「根因分析」追到 L" + fmt.Sprint(e.settings().MinDepth) + "。")
	}
	if extra != "" {
		sb.WriteString(strings.TrimSpace(" " + extra))
	}
	text := sb.String()
	question := "上次只修了表面嗎？"
	if reason == "surface_patch" {
		question = "這次修改看起來像表面修補：" + d.Summary() + "。"
	}
	// The findings accumulate over a turn: refresh this turn's card instead of stacking a new one per edit.
	if old, found := e.findReminder(prev); reason == "surface_patch" && prev != "" && found && !old.Dismissed {
		if rem, ok := e.updateReminder(prev, func(r *Reminder) {
			r.Text, r.Findings, r.Question, r.Time = text, d.Findings, question, e.now()
			if defect != "" {
				r.Defect = defect
			}
		}); ok {
			_ = h.UI().Post(PanelID, map[string]any{"type": "reminder", "reminder": rem})
			return
		}
	}
	data, _ := json.Marshal(map[string]any{"kind": reason, "findings": d.Findings, "action": "rootcause.start"})
	h.UI().Decorate(session, model.OutputItem{
		ID: model.NewID("o"), Session: session, Kind: model.OutNotice, Time: e.now(),
		Text: text, Source: ExtID, Data: data,
	})
	rem := e.addReminder(Reminder{Time: e.now(), Session: session, Reason: reason, Text: text, Findings: d.Findings,
		Defect: defect, Question: question, Project: e.projectOf("", session, nil)})
	if reason == "surface_patch" {
		e.mu.Lock()
		e.state(session).turnRem = rem.ID
		e.mu.Unlock()
	}
	_ = h.UI().Post(PanelID, map[string]any{"type": "reminder", "reminder": rem})
}

func skipped(patterns []string, path string) bool {
	for _, p := range patterns {
		if p != "" && strings.Contains(path, p) {
			return true
		}
	}
	return false
}

func joinChanges(cs []fileChange) string {
	var sb strings.Builder
	for _, c := range cs {
		sb.WriteString(c.diff)
		if !strings.HasSuffix(c.diff, "\n") {
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

func clip(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

var debugWords = []string{"bug", "fix", "error", "crash", "fail", "broken", "exception", "panic", "regression",
	"修", "錯誤", "壞", "失敗", "當機", "崩潰", "異常", "不能", "無法", "問題"}

func looksLikeDebugging(p string) bool {
	p = strings.ToLower(p)
	for _, w := range debugWords {
		if strings.Contains(p, w) {
			return true
		}
	}
	return false
}

// diffFromTool turns an edit tool call into a unified-diff-like string.
func diffFromTool(tool string, raw json.RawMessage) (path, diff string) {
	var r struct {
		ToolInput map[string]any `json:"tool_input"`
	}
	if json.Unmarshal(raw, &r) != nil || r.ToolInput == nil {
		return "", ""
	}
	in := r.ToolInput
	str := func(k string) string { s, _ := in[k].(string); return s }
	path = str("file_path")
	if path == "" {
		path = str("path")
	}
	for _, k := range []string{"patch", "input", "command"} {
		if p := str(k); strings.Contains(p, "*** Begin Patch") || strings.Contains(p, "\n@@") {
			return path, p
		}
	}
	head := "--- a/" + path + "\n+++ b/" + path + "\n@@ edit @@\n"
	pm := func(old, nw string) string {
		var sb strings.Builder
		if old != "" {
			for _, l := range strings.Split(strings.TrimSuffix(old, "\n"), "\n") {
				sb.WriteString("-" + l + "\n")
			}
		}
		if nw != "" {
			for _, l := range strings.Split(strings.TrimSuffix(nw, "\n"), "\n") {
				sb.WriteString("+" + l + "\n")
			}
		}
		return sb.String()
	}
	switch {
	case in["edits"] != nil:
		es, _ := in["edits"].([]any)
		var sb strings.Builder
		for _, x := range es {
			m, _ := x.(map[string]any)
			o, _ := m["old_string"].(string)
			n, _ := m["new_string"].(string)
			sb.WriteString("@@ edit @@\n" + pm(o, n))
		}
		if sb.Len() == 0 {
			return path, ""
		}
		return path, "--- a/" + path + "\n+++ b/" + path + "\n" + sb.String()
	case in["new_string"] != nil:
		return path, head + pm(str("old_string"), str("new_string"))
	case in["content"] != nil:
		return path, head + pm("", str("content"))
	case in["new_source"] != nil:
		return path, head + pm("", str("new_source"))
	}
	return path, ""
}
