package rootcause

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

// Run statuses. A run is "active" until it is recorded or abandoned.
const (
	StatusSubmitted = "submitted" // 已送出：按下根因分析，agent 還沒動作
	StatusAnalyzing = "analyzing" // 分析中：看到 agent 開始使用工具
	StatusAnalyzed  = "analyzed"  // 已提交分析：呼叫了 rootcause_analyze
	StatusRecorded  = "recorded"  // 已記錄：呼叫了 rootcause_record
	StatusAbandoned = "abandoned" // 已放棄：使用者取消或工作階段結束
)

const maxRuns = 50

// Layer is one rung of the L0..L4 ladder as reported by the agent.
type Layer struct {
	Level      string    `json:"level"` // "L0".."L4"
	Text       string    `json:"text"`
	Evidence   []string  `json:"evidence,omitempty"`
	Hypothesis bool      `json:"hypothesis,omitempty"`
	Time       time.Time `json:"time"`
}

// Run is one root-cause analysis in flight (or finished), shown at the top of the panel.
type Run struct {
	ID           model.ID  `json:"id"`
	Session      model.ID  `json:"session"`
	Project      model.ID  `json:"project,omitempty"`
	Title        string    `json:"title,omitempty"` // session title
	Symptom      string    `json:"symptom"`         // summary of the problem being analysed
	Status       string    `json:"status"`
	Started      time.Time `json:"started"`
	Updated      time.Time `json:"updated"`
	Ended        time.Time `json:"ended,omitempty"`
	Layers       []Layer   `json:"layers,omitempty"`
	Activity     string    `json:"activity,omitempty"` // latest tool + summary
	ActivityTime time.Time `json:"activityTime,omitempty"`
	Depth        string    `json:"depth,omitempty"`
	MeetsDepth   *bool     `json:"meetsDepth,omitempty"`
	Verdict      string    `json:"verdict,omitempty"` // skeptic verdict
	Missing      []string  `json:"missing,omitempty"`
	DefectID     model.ID  `json:"defectId,omitempty"`
	Note         string    `json:"note,omitempty"`
}

// Active reports whether the run is still in flight.
func (r *Run) Active() bool { return r.Status != StatusRecorded && r.Status != StatusAbandoned }

var layerNames = []string{"L0", "L1", "L2", "L3", "L4"}

// ParseLayer normalises "l2", "L2", "2" to "L2".
func ParseLayer(s string) (string, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "L")
	if len(s) == 1 && s[0] >= '0' && s[0] <= '4' {
		return "L" + s, true
	}
	return "", false
}

var hypRe = regexp.MustCompile(`(?i)\[\s*hypothesis\s*\]`)

// setLayer inserts or replaces a layer, keeping the slice ordered by level.
func (r *Run) setLayer(l Layer) {
	for i := range r.Layers {
		if r.Layers[i].Level == l.Level {
			r.Layers[i] = l
			return
		}
	}
	r.Layers = append(r.Layers, l)
	sort.Slice(r.Layers, func(i, j int) bool { return r.Layers[i].Level < r.Layers[j].Level })
}

func (r *Run) layer(level string) *Layer {
	for i := range r.Layers {
		if r.Layers[i].Level == level {
			return &r.Layers[i]
		}
	}
	return nil
}

func (r Run) clone() Run {
	r.Layers = append([]Layer(nil), r.Layers...)
	r.Missing = append([]string(nil), r.Missing...)
	return r
}

// ---------------------------------------------------------------- store

func (e *Ext) runsPath() string { return filepath.Join(e.host.Storage(), "runs.json") }

// loadRunsLocked reads runs.json once. Caller holds e.mu.
func (e *Ext) loadRunsLocked() {
	if e.runsLoaded || e.host == nil {
		return
	}
	e.runsLoaded = true
	b, err := os.ReadFile(e.runsPath())
	if err != nil {
		return
	}
	var rs []*Run
	if json.Unmarshal(b, &rs) == nil {
		e.runs = rs
	}
}

// saveRunsLocked writes runs.json atomically. Caller holds e.mu.
func (e *Ext) saveRunsLocked() {
	if e.host == nil {
		return
	}
	if len(e.runs) > maxRuns {
		e.runs = e.runs[len(e.runs)-maxRuns:]
	}
	b, err := json.MarshalIndent(e.runs, "", " ")
	if err != nil {
		return
	}
	tmp := e.runsPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		if os.Rename(tmp, e.runsPath()) != nil {
			_ = os.Remove(tmp)
		}
	}
	e.runsSaved = e.now()
}

func (e *Ext) activeRunLocked(session model.ID) *Run {
	for i := len(e.runs) - 1; i >= 0; i-- {
		if r := e.runs[i]; r.Session == session && r.Active() {
			return r
		}
	}
	return nil
}

// newRunLocked creates a run in StatusSubmitted. Caller holds e.mu.
func (e *Ext) newRunLocked(session model.ID) *Run {
	now := e.now()
	r := &Run{ID: model.NewID("rc"), Session: session, Status: StatusSubmitted, Started: now, Updated: now}
	if e.host != nil {
		if s, ok := e.host.Sessions().Get(session); ok {
			r.Project, r.Title = s.Project, s.Title
		}
	}
	r.Symptom = e.symptomLocked(session)
	e.runs = append(e.runs, r)
	return r
}

// symptomLocked summarises the problem: the session's last real user prompt,
// else the last user item in its output.
func (e *Ext) symptomLocked(session model.ID) string {
	if s := e.sessions[session]; s != nil && strings.TrimSpace(s.prompt) != "" {
		return clip(s.prompt, 140)
	}
	if e.host != nil {
		out := e.host.Sessions().Output(session, 50)
		for i := len(out) - 1; i >= 0; i-- {
			if out[i].Kind == model.OutUser && strings.TrimSpace(out[i].Text) != "" && !isRCAPrompt(out[i].Text) {
				return clip(out[i].Text, 140)
			}
		}
	}
	return "（沒有找到上一則問題）"
}

func isRCAPrompt(p string) bool { return strings.HasPrefix(strings.TrimSpace(p), rcaPromptHead) }

// mutateRun applies fn to the session's active run (creating one when create
// is set and none exists), then persists (unless persist is false and we saved
// recently) and pushes the update to the panel.
func (e *Ext) mutateRun(session model.ID, create, persist bool, fn func(r *Run)) (Run, bool) {
	if session == "" {
		return Run{}, false
	}
	e.mu.Lock()
	e.loadRunsLocked()
	r := e.activeRunLocked(session)
	if r == nil {
		if !create {
			e.mu.Unlock()
			return Run{}, false
		}
		r = e.newRunLocked(session)
	}
	before := r.Status
	fn(r)
	persist = persist || r.Status != before
	r.Updated = e.now()
	if !r.Active() && r.Ended.IsZero() {
		r.Ended = r.Updated
	}
	if persist || e.now().Sub(e.runsSaved) > 5*time.Second {
		e.saveRunsLocked()
	}
	out := r.clone()
	h := e.host
	e.mu.Unlock()
	if h != nil {
		_ = h.UI().Post(PanelID, map[string]any{"type": "run", "run": out})
	}
	return out, true
}

// BeginRun records a new analysis the moment it is requested. An earlier
// active run of the same session is superseded (abandoned).
func (e *Ext) BeginRun(session model.ID) Run {
	e.mu.Lock()
	e.loadRunsLocked()
	var old *Run
	if prev := e.activeRunLocked(session); prev != nil {
		prev.Status, prev.Note, prev.Ended, prev.Updated = StatusAbandoned, "已重新送出", e.now(), e.now()
		o := prev.clone()
		old = &o
	}
	r := e.newRunLocked(session)
	e.saveRunsLocked()
	out := r.clone()
	h := e.host
	e.mu.Unlock()
	if h != nil {
		if old != nil {
			_ = h.UI().Post(PanelID, map[string]any{"type": "run", "run": *old})
		}
		_ = h.UI().Post(PanelID, map[string]any{"type": "run", "run": out})
	}
	return out
}

// CancelRun abandons a run by id (user cancel, or session end).
func (e *Ext) CancelRun(id model.ID, note string) (Run, bool) {
	e.mu.Lock()
	e.loadRunsLocked()
	for _, r := range e.runs {
		if r.ID == id && r.Active() {
			r.Status, r.Note, r.Ended, r.Updated = StatusAbandoned, note, e.now(), e.now()
			e.saveRunsLocked()
			out := r.clone()
			h := e.host
			e.mu.Unlock()
			if h != nil {
				_ = h.UI().Post(PanelID, map[string]any{"type": "run", "run": out})
			}
			return out, true
		}
	}
	e.mu.Unlock()
	return Run{}, false
}

// RemoveRun deletes a finished run from the list.
func (e *Ext) RemoveRun(id model.ID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loadRunsLocked()
	for i, r := range e.runs {
		if r.ID == id && !r.Active() {
			e.runs = append(e.runs[:i], e.runs[i+1:]...)
			e.saveRunsLocked()
			return true
		}
	}
	return false
}

// Runs returns the runs, newest last. Active runs whose session no longer
// exists are abandoned first (e.g. after an app restart).
func (e *Ext) Runs() []Run {
	e.mu.Lock()
	e.loadRunsLocked()
	changed := false
	if e.host != nil {
		for _, r := range e.runs {
			if !r.Active() {
				continue
			}
			if _, ok := e.host.Sessions().Get(r.Session); !ok {
				r.Status, r.Note, r.Ended, r.Updated = StatusAbandoned, "工作階段已結束", e.now(), e.now()
				changed = true
			} else if r.Activity == "" {
				r.Activity, r.ActivityTime = e.lastToolLocked(r.Session)
			}
		}
	}
	if changed {
		e.saveRunsLocked()
	}
	out := make([]Run, len(e.runs))
	for i, r := range e.runs {
		out[i] = r.clone()
	}
	e.mu.Unlock()
	return out
}

func (e *Ext) lastToolLocked(session model.ID) (string, time.Time) {
	out := e.host.Sessions().Output(session, 30)
	for i := len(out) - 1; i >= 0; i-- {
		if t := out[i].Tool; t != nil {
			return strings.TrimSpace(t.Name + " " + t.Summary), out[i].Time
		}
	}
	return "", time.Time{}
}

// ---------------------------------------------------------------- hooks

// noteActivity moves submitted -> analyzing and records the latest tool line.
func (e *Ext) noteActivity(session model.ID, ev model.HookEvent) {
	line := strings.TrimSpace(ev.Tool + " " + toolSummary(ev.Raw))
	e.mutateRun(session, false, false, func(r *Run) {
		if r.Status == StatusSubmitted {
			r.Status = StatusAnalyzing
		}
		r.Activity, r.ActivityTime = line, e.now()
	})
}

// toolSummary picks the most telling argument of a tool call.
func toolSummary(raw json.RawMessage) string {
	var r struct {
		ToolInput map[string]any `json:"tool_input"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "path", "pattern", "query", "url", "description", "symptom", "layer"} {
		if s, ok := r.ToolInput[k].(string); ok && strings.TrimSpace(s) != "" {
			return clip(strings.Join(strings.Fields(s), " "), 80)
		}
	}
	return ""
}

// ---------------------------------------------------------------- tool handlers

// Progress is the input of rootcause_progress.
type Progress struct {
	Layer      string   `json:"layer"`
	Text       string   `json:"text"`
	Evidence   []string `json:"evidence,omitempty"`
	Hypothesis bool     `json:"hypothesis,omitempty"`
}

// Progress records one layer streamed by the agent.
func (e *Ext) Progress(caller model.ID, p Progress) (map[string]any, error) {
	lvl, ok := ParseLayer(p.Layer)
	if !ok {
		return nil, fmt.Errorf("layer 必須是 L0..L4")
	}
	if strings.TrimSpace(p.Text) == "" {
		return nil, fmt.Errorf("text 為必填")
	}
	if caller == "" {
		return nil, fmt.Errorf("沒有工作階段")
	}
	run, _ := e.mutateRun(caller, true, true, func(r *Run) {
		if r.Status == StatusSubmitted || r.Status == StatusAnalyzing {
			r.Status = StatusAnalyzing
		}
		r.setLayer(Layer{Level: lvl, Text: strings.TrimSpace(p.Text), Evidence: cleanList(p.Evidence),
			Hypothesis: p.Hypothesis || hypRe.MatchString(p.Text), Time: e.now()})
	})
	next := "繼續下一層。"
	for _, n := range layerNames {
		if run.hasLayer(n) {
			continue
		}
		next = "下一層：" + n + "。"
		break
	}
	if len(run.Layers) == len(layerNames) {
		next = "五層都已回報，請呼叫 rootcause_analyze 提交完整報告，再呼叫 rootcause_record。"
	}
	return map[string]any{"ok": true, "run": run.ID, "layer": lvl, "layers": len(run.Layers), "next": next}, nil
}

func (r Run) hasLayer(level string) bool { return r.layer(level) != nil }

func cleanList(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

// applyReport copies a report's ladder fields into the run's layers. Evidence
// streamed earlier through rootcause_progress is kept.
func (e *Ext) applyReport(r *Run, rep Report) {
	set := func(level, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		l := Layer{Level: level, Text: strings.TrimSpace(text), Hypothesis: hypRe.MatchString(text), Time: e.now()}
		if old := r.layer(level); old != nil {
			l.Evidence = old.Evidence
			l.Hypothesis = l.Hypothesis || old.Hypothesis && old.Text == l.Text
		}
		r.setLayer(l)
	}
	set("L0", rep.Symptom)
	set("L1", rep.Cause)
	set("L2", rep.Mechanism)
	set("L3", joinNonEmpty("\n", labelled("為什麼可能發生", rep.WhyPossible), labelled("為什麼沒被擋下", rep.WhyNotCaught)))
	set("L4", joinNonEmpty("\n", labelled("同類位置", strings.Join(rep.Siblings, "；")), labelled("預防", rep.Prevention)))
}

func labelled(label, s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return label + "：" + strings.TrimSpace(s)
}

// noteSubmitted marks the run analyzed and stores the report's layers.
func (e *Ext) noteSubmitted(caller model.ID, rep Report) {
	e.mutateRun(caller, true, true, func(r *Run) {
		e.applyReport(r, rep)
		r.Status = StatusAnalyzed
	})
}

// noteAnalysis stores the assessment (depth, skeptic, missing questions).
func (e *Ext) noteAnalysis(caller model.ID, a *Analysis) {
	e.mutateRun(caller, false, true, func(r *Run) {
		meets := a.MeetsDepth && !a.Surface.Surface
		r.Depth, r.MeetsDepth, r.Missing = a.Depth, &meets, append([]string(nil), a.Missing...)
		if a.Skeptic != nil {
			r.Verdict = a.Skeptic.Verdict
		}
	})
}

// noteRecorded closes the run.
func (e *Ext) noteRecorded(caller model.ID, rep Report, defect model.ID) {
	e.mutateRun(caller, true, true, func(r *Run) {
		e.applyReport(r, rep)
		r.Status, r.DefectID = StatusRecorded, defect
	})
}

// endSession abandons the session's active run (SessionEnd hook).
func (e *Ext) endSession(session model.ID) {
	e.mutateRun(session, false, true, func(r *Run) {
		r.Status, r.Note = StatusAbandoned, "工作階段結束，未記錄"
	})
}
