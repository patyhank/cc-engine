// Package skills is the self-improving skills extension (collect, distill,
// review/bypass, sync by injection, reflect, archive). Imports only
// pkg/extapi and pkg/model.
//
// OWNER: agent "rootcause-skills". See docs/PLAN.md §5.
//
// Delivery is zero-footprint: the live skills are exposed as a Claude plugin
// directory under Storage() (.claude-plugin/plugin.json + skills/<name>/SKILL.md).
// Whoever launches a session adds "--plugin-dir <dir>" (see PluginArgs); this
// package never writes to any agent's own skill directories.
package skills

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ExtID is the extension id; PanelID the right-panel view id.
const (
	ExtID   = "ext.skills"
	PanelID = "skills"
)

// Promotion policies.
const (
	PolicyReview = "review"
	PolicyBypass = "always_bypass"
)

// Settings are the user-editable settings.
type Settings struct {
	Promotion         string  `json:"promotion"`         // new skills: "review" | "always_bypass"
	RevisionPromotion string  `json:"revisionPromotion"` // revisions; "" = same as promotion
	Learner           string  `json:"learner"`           // model that distills/reflects, "agent:model"
	MinEvidence       int     `json:"minEvidence"`       // distinct evidence needed to bypass review
	ArchiveAfterDays  int     `json:"archiveAfterDays"`
	MinScore          float64 `json:"minScore"` // archive below this once enough ratings exist
	MaxPerRun         int     `json:"maxPerRun"`
	MinTurns          int     `json:"minTurns"`            // new turns in a session before it is queued (SessionEnd always queues)
	AutoMinutes       int     `json:"autoIntervalMinutes"` // 0 = manual only
}

// DefaultSettings returns the defaults.
func DefaultSettings() Settings {
	return Settings{Promotion: PolicyReview, Learner: "claude:haiku", MinEvidence: 2, ArchiveAfterDays: 30, MinScore: 0.3, MaxPerRun: 5, MinTurns: 8}
}

func normPolicy(p, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "bypass", "always_bypass", "always-bypass":
		return PolicyBypass
	case "review":
		return PolicyReview
	}
	return fallback
}

// PolicyFor returns the effective policy for a candidate kind.
func (s Settings) PolicyFor(kind string) string {
	base := normPolicy(s.Promotion, PolicyReview)
	if kind == KindRevision {
		return normPolicy(s.RevisionPromotion, base)
	}
	return base
}

// ShouldBypass applies the promotion policy: the candidate goes live without
// review only under always_bypass, with scan-clean content and (for new
// skills) at least MinEvidence distinct pieces of evidence.
func ShouldBypass(s Settings, c Candidate) bool {
	if s.PolicyFor(c.Kind) != PolicyBypass || len(c.Warnings) > 0 {
		return false
	}
	if issues := Scan(c.Name + "\n" + c.Description + "\n" + c.Body); len(issues) > 0 {
		return false
	}
	if c.Kind == KindNew {
		min := s.MinEvidence
		if min < 1 {
			min = 1
		}
		return c.DistinctEvidence() >= min
	}
	return true
}

const settingsSchema = `{"type":"object","properties":{
"promotion":{"type":"string","enum":["review","always_bypass"],"default":"review","title":"新 skill 上線方式"},
"revisionPromotion":{"type":"string","enum":["","review","always_bypass"],"default":"","title":"修訂版上線方式（空白 = 同上）"},
"learner":{"type":"string","default":"claude:haiku","title":"萃取/反思使用的模型"},
"minEvidence":{"type":"integer","minimum":1,"default":2,"title":"免審核所需的最少證據數"},
"archiveAfterDays":{"type":"integer","minimum":1,"default":30,"title":"多少天沒用就封存"},
"minScore":{"type":"number","minimum":0,"maximum":1,"default":0.3,"title":"低於此分數封存"},
"maxPerRun":{"type":"integer","minimum":1,"default":5,"title":"每次萃取最多處理幾筆"},
"minTurns":{"type":"integer","minimum":1,"default":8,"title":"新增幾輪對話後才排入萃取（結束工作階段一定排入）"},
"autoIntervalMinutes":{"type":"integer","minimum":0,"default":0,"title":"自動萃取/反思間隔（分鐘，0 = 手動）"}}}`

// Ext is the skills extension.
type Ext struct {
	mu     sync.Mutex
	host   extapi.Host
	lib    *Library
	set    Settings
	used   map[model.ID]map[string]time.Time // session -> skill -> last use
	cancel context.CancelFunc
	busy   sync.Mutex // serializes distill/reflect runs
	stMu   sync.Mutex // guards sessions.json / tokens.json
	now    func() time.Time
}

// New returns the extension.
func New() *Ext {
	return &Ext{used: map[model.ID]map[string]time.Time{}, now: time.Now, set: DefaultSettings()}
}

var _ extapi.Extension = (*Ext)(nil)
var _ extapi.HookHandler = (*Ext)(nil)

// Manifest implements extapi.Extension.
func (e *Ext) Manifest() extapi.Manifest {
	return extapi.Manifest{
		ID: ExtID, Name: "Skills 自我進化", Version: "0.1.0", Builtin: true,
		Description: "從完成的工作萃取 skill，審核上線、追蹤使用、反思修訂與封存",
		Permissions: []extapi.Permission{extapi.PermCallModels, extapi.PermReadProject},
		Contributes: extapi.Contributes{
			Commands: []extapi.Command{
				{ID: "skills.distill", Title: "Skills：萃取候選", Run: e.cmdDistill},
				{ID: "skills.reflect", Title: "Skills：反思並提出修訂", Run: e.cmdReflect},
				{ID: "skills.archive", Title: "Skills：封存沒在用的 skill", Run: e.cmdArchive},
			},
			MCPTools: e.tools(),
			Hooks:    []string{"UserPromptSubmit", "PostToolUse", "Stop", "SessionEnd"},
			Panels: []extapi.Panel{{ID: PanelID, Title: "Skills", Icon: "lightbulb",
				Assets: panelAssets(), Entry: "index.html"}},
			StatusItems: []extapi.StatusItem{{ID: "skills", Title: "Skills"}},
			Settings:    json.RawMessage(settingsSchema),
		},
	}
}

// Activate implements extapi.Extension.
func (e *Ext) Activate(ctx context.Context, h extapi.Host) error {
	e.mu.Lock()
	e.host = h
	e.lib = OpenLibrary(h.Storage())
	e.lib.now = e.now
	e.loadSettings()
	auto := e.set.AutoMinutes
	e.mu.Unlock()
	if _, _, err := e.rebuildAndPublish(); err != nil {
		return err
	}
	rctx, cancel := context.WithCancel(context.Background())
	e.mu.Lock()
	e.cancel = cancel
	e.mu.Unlock()
	ch, unsub := h.Events().Subscribe(model.EvTask, model.EvExtension)
	go func() {
		defer unsub()
		var tick <-chan time.Time
		if auto > 0 {
			t := time.NewTicker(time.Duration(auto) * time.Minute)
			defer t.Stop()
			tick = t.C
		}
		for {
			select {
			case <-rctx.Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				e.onEvent(ev)
			case <-tick:
				_, _ = e.RunCycle(rctx)
			}
		}
	}()
	return nil
}

// Deactivate implements extapi.Extension.
func (e *Ext) Deactivate() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	return nil
}

func (e *Ext) loadSettings() {
	s := DefaultSettings()
	if e.host != nil {
		_ = e.host.Settings(&s)
	}
	if s.MinEvidence < 1 {
		s.MinEvidence = 2
	}
	if s.ArchiveAfterDays < 1 {
		s.ArchiveAfterDays = 30
	}
	if s.MaxPerRun < 1 {
		s.MaxPerRun = 5
	}
	if s.Learner == "" {
		s.Learner = "claude:sonnet"
	}
	e.set = s
}

func (e *Ext) settings() Settings {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loadSettings()
	return e.set
}

// Library exposes the store (for the app's own views and tests).
func (e *Ext) Library() *Library { return e.lib }

// ---------------------------------------------------------------- plugin dir

// PluginDir regenerates and returns the plugin directory plus the number of
// live skills. It is the single entry point other owners use: when n > 0 add
// "--plugin-dir <dir>" to the claude launch (see PluginArgs).
func (e *Ext) PluginDir() (dir string, n int, err error) { return e.rebuildAndPublish() }

// PluginArgs returns ["--plugin-dir", dir] for claude, or nil when there are
// no live skills (or the extension is inactive).
func (e *Ext) PluginArgs() []string {
	if e.lib == nil {
		return nil
	}
	dir, n, err := e.lib.RebuildPlugin()
	if err != nil || n == 0 {
		return nil
	}
	return []string{"--plugin-dir", dir}
}

func (e *Ext) rebuildAndPublish() (string, int, error) {
	dir, n, err := e.lib.RebuildPlugin()
	if err != nil {
		return dir, n, err
	}
	data, _ := json.Marshal(map[string]any{"type": "plugin_dir", "dir": dir, "skills": n})
	e.host.Events().Publish(model.Event{ID: model.NewID("e"), Kind: model.EvExtension, Time: e.now(), Source: ExtID, Data: data})
	e.host.UI().SetStatus("skills", fmt.Sprintf("%d skills", n))
	return dir, n, nil
}

// ---------------------------------------------------------------- hooks / events

var correctionRe = regexp.MustCompile(`(?i)不對|不是這樣|改回去|錯了|不要這樣|重來|\b(wrong|revert (that|it)|undo that|that'?s not (right|what))\b`)

// OnHook implements extapi.HookHandler.
func (e *Ext) OnHook(ctx context.Context, h extapi.Host, ev model.HookEvent, session model.ID) {
	if e.lib == nil {
		return
	}
	switch ev.Name {
	case "Stop", "SessionEnd":
		tr := ev.Transcript
		if tr == "" {
			if s, ok := h.Sessions().Get(session); ok {
				tr = s.Transcript
			}
		}
		// Stop fires every turn: queue a session only after MinTurns new
		// turns; SessionEnd queues whatever is left.
		if ev.Name == "Stop" && !e.noteTurn(session) {
			return
		}
		if ev.Name == "SessionEnd" && e.sessionState(session).Turns == 0 {
			return
		}
		_ = e.lib.Enqueue(QueueEntry{Session: session, Transcript: tr, Source: "hook:" + ev.Name})
	case "PostToolUse":
		if ev.Tool != "Skill" {
			return
		}
		name := skillFromRaw(ev.Raw)
		if name == "" || !e.hasSkill(name) {
			return
		}
		_ = e.lib.RecordUsage(UsageEvent{Skill: name, Session: session, Type: UseInvoke})
		e.mu.Lock()
		if e.used[session] == nil {
			e.used[session] = map[string]time.Time{}
		}
		e.used[session][name] = e.now()
		e.mu.Unlock()
	case "UserPromptSubmit":
		if !correctionRe.MatchString(ev.Prompt) {
			return
		}
		e.mu.Lock()
		var hit []string
		for n, t := range e.used[session] {
			if e.now().Sub(t) < 30*time.Minute {
				hit = append(hit, n)
			}
		}
		e.mu.Unlock()
		for _, n := range hit {
			_ = e.lib.RecordUsage(UsageEvent{Skill: n, Session: session, Type: UseCorrect, Note: clip(ev.Prompt, 200)})
		}
	}
	if ev.Name == "SessionEnd" {
		e.mu.Lock()
		delete(e.used, session)
		e.mu.Unlock()
	}
}

func (e *Ext) hasSkill(name string) bool {
	_, err := os.Stat(e.lib.p("library", name, "SKILL.md"))
	return err == nil
}

// skillFromRaw extracts the invoked skill from a Skill tool call and strips
// the plugin prefix ("cce-skills:name" -> "name"); other plugins' skills are
// ignored by returning "" when the prefix names a different plugin.
func skillFromRaw(raw json.RawMessage) string {
	var r struct {
		ToolInput map[string]any `json:"tool_input"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return ""
	}
	for _, k := range []string{"skill", "name", "command"} {
		if s, _ := r.ToolInput[k].(string); s != "" {
			s = strings.TrimPrefix(strings.TrimSpace(s), "/")
			if i := strings.Index(s, ":"); i >= 0 {
				if s[:i] != PluginName {
					return ""
				}
				s = s[i+1:]
			}
			return s
		}
	}
	return ""
}

func (e *Ext) onEvent(ev model.Event) {
	switch ev.Kind {
	case model.EvTask:
		var t model.Task
		if json.Unmarshal(ev.Data, &t) != nil || t.State != model.TaskDone {
			return
		}
		_ = e.lib.Enqueue(QueueEntry{Task: t.ID, Session: t.Session, Title: t.Title, Goal: t.Goal, Result: t.Result, Source: "task"})
	case model.EvExtension:
		if ev.Source != "ext.rootcause" {
			return
		}
		var d struct {
			Type    string   `json:"type"`
			ID      string   `json:"id"`
			Tags    []string `json:"tags"`
			Module  string   `json:"module"`
			Symptom string   `json:"symptom"`
			Cause   string   `json:"cause"`
		}
		if json.Unmarshal(ev.Data, &d) != nil || d.Type != "defect.recurring" {
			return
		}
		_ = e.lib.Enqueue(QueueEntry{Task: model.ID("defect-" + d.ID), Source: "defect",
			Title:  "Recurring defect pattern in " + d.Module,
			Goal:   "Recurring root cause (tags: " + strings.Join(d.Tags, ", ") + "). Latest symptom: " + d.Symptom,
			Result: "Cause: " + d.Cause + "\nWrite a project-specific debugging skill only if this pattern is reusable."})
	}
}

func clip(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

// ---------------------------------------------------------------- commands

func (e *Ext) cmdDistill(ctx context.Context, h extapi.Host, c extapi.CommandContext) error {
	n, err := e.Distill(ctx)
	h.UI().Notify(model.Notification{Level: "info", Text: fmt.Sprintf("Skills 萃取完成：%d 個新候選", n)})
	return err
}

func (e *Ext) cmdReflect(ctx context.Context, h extapi.Host, c extapi.CommandContext) error {
	n, err := e.Reflect(ctx)
	h.UI().Notify(model.Notification{Level: "info", Text: fmt.Sprintf("Skills 反思完成：%d 個修訂候選", n)})
	return err
}

func (e *Ext) cmdArchive(ctx context.Context, h extapi.Host, c extapi.CommandContext) error {
	names, err := e.ArchiveStale()
	h.UI().Notify(model.Notification{Level: "info", Text: fmt.Sprintf("已封存 %d 個 skill", len(names))})
	return err
}

// RunCycle distills, reflects and archives once.
func (e *Ext) RunCycle(ctx context.Context) (string, error) {
	nd, err := e.Distill(ctx)
	if err != nil {
		return "", err
	}
	nr, err := e.Reflect(ctx)
	if err != nil {
		return "", err
	}
	arch, err := e.ArchiveStale()
	return fmt.Sprintf("distilled=%d revisions=%d archived=%d", nd, nr, len(arch)), err
}

// submit stores a candidate and applies the promotion policy.
func (e *Ext) submit(c Candidate) (Candidate, bool, error) {
	set := e.settings()
	stored, err := e.lib.AddCandidate(c)
	if err != nil {
		return Candidate{}, false, err
	}
	if ShouldBypass(set, stored) {
		if _, err := e.lib.Adopt(stored.ID, nil, "bypass"); err != nil {
			return stored, false, err
		}
		stored.Status = StatusAdopted
		e.published()
		e.host.UI().Notify(model.Notification{Level: "info", Text: fmt.Sprintf("Skill「%s」已自動上線", stored.Name)})
		return stored, true, nil
	}
	e.host.UI().Notify(model.Notification{Level: "info", Text: fmt.Sprintf("Skill 候選「%s」等待審核", stored.Name)})
	e.post("candidate")
	return stored, false, nil
}

func (e *Ext) published() {
	_, _, _ = e.rebuildAndPublish()
	e.post("library")
}

func (e *Ext) post(kind string) {
	_ = e.host.UI().Post(PanelID, map[string]any{"type": kind})
}
