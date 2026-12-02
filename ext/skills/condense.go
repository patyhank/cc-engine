package skills

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

const (
	// maxMaterialChars caps the condensed material sent to the learner.
	maxMaterialChars = 12000
	// toolSummaryChars truncates a tool call summary (its "output").
	toolSummaryChars = 200
	// minUserTurns / minMaterialChars: below these a session is trivial.
	minUserTurns     = 3
	minMaterialChars = 1500
	// outputScan is how many parsed output items are read per session.
	outputScan = 400
)

// charsPerToken is the token estimation heuristic.
const charsPerToken = 3.5

func estimateTokens(s string) int {
	n := len([]rune(s))
	return int(float64(n)/charsPerToken + 0.999)
}

// Material is what the learner reads for one queue entry.
type Material struct {
	Text      string
	UserTurns int
	Skip      bool      // trivial or nothing new: drop without a model call
	Offset    int64     // raw transcript size when read (new offset)
	LastTime  time.Time // newest parsed output item included
	Raw       bool
}

// Condense renders parsed output items (after since) as compact text: user and
// assistant text, tool name + summary, each clipped; the newest items win when
// the cap is exceeded. It returns the text, the number of user turns and the
// newest item time.
func Condense(items []model.OutputItem, since time.Time, limit int) (string, int, time.Time) {
	var lines []string
	turns := 0
	last := since
	for _, it := range items {
		if !since.IsZero() && !it.Time.After(since) {
			continue
		}
		var line string
		switch it.Kind {
		case model.OutUser:
			if strings.TrimSpace(it.Text) == "" {
				continue
			}
			turns++
			line = "USER: " + clip(it.Text, 1200)
		case model.OutAssistant:
			if strings.TrimSpace(it.Text) == "" {
				continue
			}
			line = "ASSISTANT: " + clip(it.Text, 1500)
		case model.OutTool:
			if it.Tool == nil {
				continue
			}
			line = "TOOL " + it.Tool.Name + ": " + clip(it.Tool.Summary, toolSummaryChars)
			if it.Tool.Status != "" && it.Tool.Status != "ok" && it.Tool.Status != "done" {
				line += " [" + it.Tool.Status + "]"
			}
		default:
			continue
		}
		if it.Time.After(last) {
			last = it.Time
		}
		lines = append(lines, line)
	}
	// keep the newest lines within the cap
	total, from := 0, len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		n := len([]rune(lines[i])) + 1
		if total+n > limit {
			break
		}
		total += n
		from = i
	}
	return strings.Join(lines[from:], "\n"), turns, last
}

// material gathers what the learner reads for one queue entry. Hook (session)
// entries are condensed from parsed output since the last distill; trivial
// sessions are skipped.
func (e *Ext) material(q QueueEntry) Material {
	var m Material
	var sb strings.Builder
	if q.Title != "" || q.Goal != "" || q.Result != "" {
		fmt.Fprintf(&sb, "Task: %s\nGoal: %s\nResult: %s\n\n", q.Title, q.Goal, q.Result)
	}
	isHook := strings.HasPrefix(q.Source, "hook:")
	st := e.sessionState(q.Session)
	if isHook && q.Session != "" {
		items := e.host.Sessions().Output(q.Session, outputScan)
		if len(items) > 0 {
			text, turns, last := Condense(items, st.LastTime, maxMaterialChars)
			m.UserTurns, m.LastTime = turns, last
			if turns < minUserTurns || len([]rune(text)) < minMaterialChars {
				m.Skip = true
				return m
			}
			m.Text = sb.String() + "Session activity (condensed):\n" + text
			return m
		}
	}
	if q.Transcript != "" {
		if f, err := os.Open(q.Transcript); err == nil {
			if stt, err := f.Stat(); err == nil {
				size := stt.Size()
				off := st.Offset
				if off > size || off < 0 {
					off = 0
				}
				if size-off > maxMaterialChars {
					off = size - maxMaterialChars
				}
				buf := make([]byte, size-off)
				n, _ := f.ReadAt(buf, off)
				m.Offset, m.Raw = size, true
				if isHook && n < minMaterialChars {
					f.Close()
					m.Skip = true
					return m
				}
				sb.WriteString("Transcript (raw tail):\n" + string(buf[:n]))
			}
			f.Close()
		}
	}
	if sb.Len() == 0 && q.Session != "" {
		text, turns, last := Condense(e.host.Sessions().Output(q.Session, 80), st.LastTime, maxMaterialChars)
		m.UserTurns, m.LastTime = turns, last
		sb.WriteString(text)
	}
	m.Text = sb.String()
	return m
}

// ---------------------------------------------------------------- per-session state

// SessionState is the per-session distill bookkeeping (sessions.json).
type SessionState struct {
	Turns    int       `json:"turns"`              // Stop hooks since the last distill
	Offset   int64     `json:"offset,omitempty"`   // raw transcript bytes already distilled
	LastTime time.Time `json:"lastTime,omitempty"` // newest parsed output item already distilled
}

func (e *Ext) loadStates() map[model.ID]SessionState {
	m := map[model.ID]SessionState{}
	_ = readJSONFile(e.lib.p("sessions.json"), &m)
	return m
}

func (e *Ext) sessionState(id model.ID) SessionState {
	e.stMu.Lock()
	defer e.stMu.Unlock()
	return e.loadStates()[id]
}

func (e *Ext) updateState(id model.ID, f func(*SessionState)) SessionState {
	e.stMu.Lock()
	defer e.stMu.Unlock()
	all := e.loadStates()
	s := all[id]
	f(&s)
	all[id] = s
	_ = writeJSONFile(e.lib.p("sessions.json"), all)
	return s
}

// commitMaterial records that m was distilled: the offset advances and the
// turn counter resets; a session that ended is forgotten.
func (e *Ext) commitMaterial(q QueueEntry, m Material) {
	if q.Session == "" || !strings.HasPrefix(q.Source, "hook:") {
		return
	}
	if q.Source == "hook:SessionEnd" {
		e.stMu.Lock()
		all := e.loadStates()
		delete(all, q.Session)
		_ = writeJSONFile(e.lib.p("sessions.json"), all)
		e.stMu.Unlock()
		return
	}
	e.updateState(q.Session, func(s *SessionState) {
		s.Turns = 0
		if m.Raw {
			s.Offset = m.Offset
		}
		if m.LastTime.After(s.LastTime) {
			s.LastTime = m.LastTime
		}
	})
}

// noteTurn counts one finished turn (Stop) and reports whether the session now
// has enough new turns to be queued.
func (e *Ext) noteTurn(id model.ID) bool {
	s := e.updateState(id, func(s *SessionState) { s.Turns++ })
	n := e.settings().MinTurns
	if n < 1 {
		n = 1
	}
	return s.Turns >= n
}

// ---------------------------------------------------------------- token accounting

// TokenStats is the running token accounting (tokens.json).
type TokenStats struct {
	Total        int       `json:"total"` // tokens used by distill + reflect
	DistillTotal int       `json:"distillTotal"`
	ReflectTotal int       `json:"reflectTotal"`
	Runs         int       `json:"runs"`
	LastRun      int       `json:"lastRun"`      // tokens of the last run
	LastEstimate int       `json:"lastEstimate"` // heuristic estimate of that run's input
	LastKind     string    `json:"lastKind,omitempty"`
	LastTime     time.Time `json:"lastTime,omitempty"`
}

// tokensUsed returns the response's reported usage, else an estimate of
// prompt + reply.
func tokensUsed(resp extapi.CompleteResponse, prompt string) (int, bool) {
	if n := resp.Usage.InputTokens + resp.Usage.OutputTokens; n > 0 {
		return n, false
	}
	return estimateTokens(prompt) + estimateTokens(resp.Text), true
}

func (e *Ext) addTokens(kind string, used, est int) {
	if used == 0 && est == 0 {
		return
	}
	e.stMu.Lock()
	defer e.stMu.Unlock()
	var t TokenStats
	_ = readJSONFile(e.lib.p("tokens.json"), &t)
	t.Total += used
	if kind == "reflect" {
		t.ReflectTotal += used
	} else {
		t.DistillTotal += used
	}
	t.Runs++
	t.LastRun, t.LastEstimate, t.LastKind, t.LastTime = used, est, kind, e.now()
	_ = writeJSONFile(e.lib.p("tokens.json"), t)
}

// TokenInfo is the panel's token summary, including the estimate for the next
// distill run.
func (e *Ext) TokenInfo() map[string]any {
	e.stMu.Lock()
	var t TokenStats
	_ = readJSONFile(e.lib.p("tokens.json"), &t)
	e.stMu.Unlock()
	return map[string]any{"stats": t, "nextEstimate": e.EstimateNext()}
}

// EstimateNext estimates the input tokens of the next Distill run.
func (e *Ext) EstimateNext() int {
	set := e.settings()
	queue := e.lib.Queue()
	if len(queue) > set.MaxPerRun {
		queue = queue[:set.MaxPerRun]
	}
	existing := estimateTokens(e.existingList())
	total := 0
	for _, q := range queue {
		m := e.material(q)
		if m.Skip || strings.TrimSpace(m.Text) == "" {
			continue
		}
		total += estimateTokens(distillSystem) + existing + estimateTokens(m.Text)
	}
	return total
}

func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSONFile(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFile(path, b)
}
