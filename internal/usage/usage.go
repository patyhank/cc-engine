// Package usage tracks per-agent quota and token usage ("fuel meters"):
// percentage of the 5-hour and weekly limits used, reset countdown, the time
// left at the current burn rate, plus today's tokens / estimated cost.
//
// Sources (all read-only, nothing is written to an agent's config dir):
//
//   - Claude Code: the statusLine command injected through the per-session
//     --settings file ("<exe> statusline claude --session <id>") receives JSON
//     with rate_limits.five_hour / seven_day; ParseClaudeStatusline decodes it.
//     Without statusline data, ScanClaude reads ~/.claude/projects/**.jsonl
//     usage fields (ccusage style: today and the active 5h block).
//   - Codex: rollout JSONL token_count events carry rate_limits (ReadCodex).
//   - opencode: token totals from opencode.db (ReadOpenCode).
//   - grok / agy: no limit info and no reader yet; callers may feed totals
//     through Tracker.SetTotals.
//
// The Tracker aggregates everything, publishes model.EvUsage events and
// serves Snapshot() (binding method usage.get, see app/usage.go).
//
// OWNER: agent "bridge" (usage extension, docs/PLAN.md §6).
package usage

import (
	"encoding/json"
	"sort"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

// Window names.
const (
	Window5h = "5h"
	Window7d = "7d"
)

// Severity thresholds (percent used): ok < 70, warn < 90, err >= 90.
const (
	WarnPct = 70
	ErrPct  = 90
)

// Severity maps a used percentage to "ok", "warn" or "err".
func Severity(pct float64) string {
	switch {
	case pct >= ErrPct:
		return "err"
	case pct >= WarnPct:
		return "warn"
	}
	return "ok"
}

// Limit is one rate-limit window of an agent.
type Limit struct {
	Window              string    `json:"window"` // "5h", "7d" or e.g. "2h"
	UsedPct             float64   `json:"usedPct"`
	ResetsAt            time.Time `json:"resetsAt,omitzero"`
	WindowMinutes       int       `json:"windowMinutes,omitempty"`
	UpdatedAt           time.Time `json:"updatedAt,omitzero"`
	BurnPctPerHour      float64   `json:"burnPctPerHour"`      // 0 = unknown
	EstTimeToLimitSec   int64     `json:"estTimeToLimitSec"`   // 0 = unknown or already exhausted
	ExhaustsBeforeReset bool      `json:"exhaustsBeforeReset"` // the limit runs out before it resets
	ResetsInSec         int64     `json:"resetsInSec"`         // 0 when unknown
	Severity            string    `json:"severity"`
}

// Block is the active 5-hour billing block derived from transcripts.
type Block struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Tokens  int64     `json:"tokens"`
	CostUSD float64   `json:"costUsd"`
}

// Totals are token counts derived from transcripts / databases.
type Totals struct {
	TokensToday     int64   `json:"tokensToday"`     // input+output+cache (ccusage style total)
	TokensTodayIO   int64   `json:"tokensTodayIo"`   // input+output only
	CostToday       float64 `json:"costToday"`       // USD, estimate
	TokensLastHour  int64   `json:"tokensLastHour"`  // input+output in the last 60 minutes
	Block           *Block  `json:"block,omitempty"` // active 5h block, when known
	CostIsEstimated bool    `json:"costIsEstimated"`
}

// AgentUsage is the meter data of one agent.
type AgentUsage struct {
	Agent             model.AgentID `json:"agent"`
	Limits            []Limit       `json:"limits"`
	TokensToday       int64         `json:"tokensToday"`
	TokensTodayIO     int64         `json:"tokensTodayIo"`
	CostToday         float64       `json:"costToday"`
	BurnRatePerHour   int64         `json:"burnRatePerHour"` // tokens per hour (last 60 min, input+output)
	EstTimeToLimitSec int64         `json:"estTimeToLimit"`  // soonest limit that exhausts before reset; 0 = none/unknown
	Block             *Block        `json:"block,omitempty"`
	Model             string        `json:"model,omitempty"` // last model seen (statusline)
	Source            string        `json:"source"`          // "statusline", "codex", "transcript", ...
	UpdatedAt         time.Time     `json:"updatedAt,omitzero"`
}

// Snapshot is what usage.get returns and what EvUsage events carry (Agents
// holding just the changed agent).
type Snapshot struct {
	Now    time.Time    `json:"now"`
	Agents []AgentUsage `json:"agents"`
}

// Sample is one observation of live limits from an agent.
type Sample struct {
	Agent      model.AgentID
	Session    string
	Time       time.Time
	Model      string
	Limits     []Limit
	CostUSD    float64 // session total cost (statusline)
	ContextPct float64 // context window used, -1 unknown
	Source     string
}

// Options configures a Tracker. Zero values use the defaults.
type Options struct {
	Now          func() time.Time
	Publish      func(model.Event) // receives EvUsage events; may be nil
	PublishEvery time.Duration     // min gap between events per agent when nothing changed (default 15s)
	RefreshEvery time.Duration     // min gap between transcript scans (default 30s)
	Sources      Sources
}

type point struct {
	t   time.Time
	pct float64
}

type limitState struct {
	Limit
	hist []point
}

type agentState struct {
	limits   map[string]*limitState
	totals   Totals
	haveTot  bool
	model    string
	source   string
	updated  time.Time
	lastPub  time.Time
	lastSent string
}

// Tracker aggregates usage for all agents. Safe for concurrent use.
type Tracker struct {
	opt Options
	mu  sync.Mutex
	ag  map[model.AgentID]*agentState

	lastRefresh time.Time
}

// NewTracker creates a Tracker.
func NewTracker(o Options) *Tracker {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PublishEvery <= 0 {
		o.PublishEvery = 15 * time.Second
	}
	if o.RefreshEvery <= 0 {
		o.RefreshEvery = 30 * time.Second
	}
	return &Tracker{opt: o, ag: map[model.AgentID]*agentState{}}
}

// SetPublish replaces the EvUsage event sink (the app wires the bus late).
func (t *Tracker) SetPublish(f func(model.Event)) {
	t.mu.Lock()
	t.opt.Publish = f
	t.mu.Unlock()
}

func (t *Tracker) state(a model.AgentID) *agentState {
	s := t.ag[a]
	if s == nil {
		s = &agentState{limits: map[string]*limitState{}}
		t.ag[a] = s
	}
	return s
}

// Observe records live limits. A sample older than what is stored for a
// window is ignored. It publishes an EvUsage event when something changed.
func (t *Tracker) Observe(sm Sample) {
	if sm.Agent == "" {
		return
	}
	now := t.opt.Now()
	if sm.Time.IsZero() {
		sm.Time = now
	}
	t.mu.Lock()
	s := t.state(sm.Agent)
	for _, l := range sm.Limits {
		if l.Window == "" {
			continue
		}
		cur := s.limits[l.Window]
		if cur != nil && sm.Time.Before(cur.UpdatedAt) {
			continue
		}
		if cur == nil {
			cur = &limitState{}
			s.limits[l.Window] = cur
		}
		if !cur.ResetsAt.IsZero() && !l.ResetsAt.IsZero() && absDur(cur.ResetsAt.Sub(l.ResetsAt)) > 2*time.Minute {
			cur.hist = nil // a new window started
		}
		cur.Limit = l
		cur.UpdatedAt = sm.Time
		if n := len(cur.hist); n == 0 || cur.hist[n-1].pct != l.UsedPct || sm.Time.Sub(cur.hist[n-1].t) >= time.Minute {
			cur.hist = append(cur.hist, point{sm.Time, l.UsedPct})
			if len(cur.hist) > 120 {
				cur.hist = cur.hist[len(cur.hist)-120:]
			}
		}
	}
	if sm.Model != "" {
		s.model = sm.Model
	}
	if sm.Source != "" {
		s.source = sm.Source
	}
	if sm.Time.After(s.updated) {
		s.updated = sm.Time
	}
	ev, ok := t.eventLocked(sm.Agent, now)
	pub := t.opt.Publish
	t.mu.Unlock()
	if ok && pub != nil {
		pub(ev)
	}
}

// SetTotals stores transcript-derived totals for an agent (also the entry
// point for agents without a reader: grok, agy).
func (t *Tracker) SetTotals(a model.AgentID, tot Totals) {
	now := t.opt.Now()
	t.mu.Lock()
	s := t.state(a)
	s.totals, s.haveTot = tot, true
	if s.source == "" {
		s.source = "transcript"
	}
	if s.updated.IsZero() {
		s.updated = now
	}
	ev, ok := t.eventLocked(a, now)
	pub := t.opt.Publish
	t.mu.Unlock()
	if ok && pub != nil {
		pub(ev)
	}
}

// eventLocked builds the EvUsage event for one agent unless nothing changed
// since the last one and PublishEvery has not elapsed.
func (t *Tracker) eventLocked(a model.AgentID, now time.Time) (model.Event, bool) {
	s := t.ag[a]
	u := t.agentLocked(a, s, now)
	b, err := json.Marshal(Snapshot{Now: now, Agents: []AgentUsage{u}})
	if err != nil {
		return model.Event{}, false
	}
	// Change detection ignores the clock-dependent fields.
	key := changeKey(u)
	if key == s.lastSent && now.Sub(s.lastPub) < t.opt.PublishEvery {
		return model.Event{}, false
	}
	s.lastSent, s.lastPub = key, now
	return model.Event{ID: model.NewID("e"), Kind: model.EvUsage, Time: now, Source: "usage:" + string(a), Data: b}, true
}

func changeKey(u AgentUsage) string {
	type k struct {
		L []Limit
		T int64
		C float64
	}
	l := append([]Limit(nil), u.Limits...)
	for i := range l {
		l[i].ResetsInSec, l[i].EstTimeToLimitSec, l[i].BurnPctPerHour = 0, 0, 0
	}
	b, _ := json.Marshal(k{l, u.TokensToday, u.CostToday})
	return string(b)
}

// Snapshot returns the current meters of all agents that have data, in
// model.AllAgents order.
func (t *Tracker) Snapshot() Snapshot {
	now := t.opt.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	out := Snapshot{Now: now, Agents: []AgentUsage{}}
	for _, a := range model.AllAgents {
		if s := t.ag[a]; s != nil {
			if u := t.agentLocked(a, s, now); len(u.Limits) > 0 || u.TokensToday > 0 || u.Block != nil {
				out.Agents = append(out.Agents, u)
			}
		}
	}
	return out
}

func (t *Tracker) agentLocked(a model.AgentID, s *agentState, now time.Time) AgentUsage {
	u := AgentUsage{Agent: a, Limits: []Limit{}, Model: s.model, Source: s.source, UpdatedAt: s.updated}
	for _, ls := range s.limits {
		if !ls.ResetsAt.IsZero() && !ls.ResetsAt.After(now) {
			continue // the window rolled over since the last sample
		}
		l := ls.Limit
		l.Severity = Severity(l.UsedPct)
		if !l.ResetsAt.IsZero() {
			l.ResetsInSec = int64(l.ResetsAt.Sub(now).Seconds())
		}
		l.BurnPctPerHour = burnPctPerHour(ls.hist, l, now)
		l.EstTimeToLimitSec, l.ExhaustsBeforeReset = estimate(l, now)
		u.Limits = append(u.Limits, l)
	}
	sort.Slice(u.Limits, func(i, j int) bool { return windowOrder(u.Limits[i]) < windowOrder(u.Limits[j]) })
	for _, l := range u.Limits {
		if l.ExhaustsBeforeReset && l.EstTimeToLimitSec > 0 && (u.EstTimeToLimitSec == 0 || l.EstTimeToLimitSec < u.EstTimeToLimitSec) {
			u.EstTimeToLimitSec = l.EstTimeToLimitSec
		}
	}
	if s.haveTot {
		u.TokensToday, u.TokensTodayIO, u.CostToday = s.totals.TokensToday, s.totals.TokensTodayIO, s.totals.CostToday
		u.BurnRatePerHour = s.totals.TokensLastHour
		if b := s.totals.Block; b != nil && b.End.After(now) {
			u.Block = b
		}
	}
	return u
}

func windowOrder(l Limit) int {
	if l.WindowMinutes > 0 {
		return l.WindowMinutes
	}
	switch l.Window {
	case Window5h:
		return 300
	case Window7d:
		return 10080
	}
	return 1 << 30
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// burnPctPerHour estimates how fast a limit is being consumed: the slope of
// the samples seen within the last hour of the same window when they span at
// least 5 minutes and grew, else the average over the elapsed window
// (claude-fuel style). 0 means unknown.
func burnPctPerHour(hist []point, l Limit, now time.Time) float64 {
	if n := len(hist); n >= 2 {
		last := hist[n-1]
		first := last
		for _, p := range hist {
			if now.Sub(p.t) <= time.Hour {
				first = p
				break
			}
		}
		if dt := last.t.Sub(first.t); dt >= 5*time.Minute && last.pct > first.pct {
			return (last.pct - first.pct) / dt.Hours()
		}
	}
	win := time.Duration(l.WindowMinutes) * time.Minute
	if win == 0 {
		switch l.Window {
		case Window5h:
			win = 5 * time.Hour
		case Window7d:
			win = 7 * 24 * time.Hour
		}
	}
	if win > 0 && !l.ResetsAt.IsZero() && l.UsedPct > 0 {
		elapsed := win - l.ResetsAt.Sub(now)
		if elapsed > win {
			elapsed = win
		}
		if elapsed >= 5*time.Minute {
			return l.UsedPct / elapsed.Hours()
		}
	}
	return 0
}

// estimate returns the time until the limit is exhausted at the burn rate
// and whether that happens before it resets.
func estimate(l Limit, now time.Time) (sec int64, beforeReset bool) {
	if l.UsedPct >= 100 {
		return 0, !l.ResetsAt.IsZero()
	}
	if l.BurnPctPerHour <= 0 {
		return 0, false
	}
	d := time.Duration((100 - l.UsedPct) / l.BurnPctPerHour * float64(time.Hour))
	if !l.ResetsAt.IsZero() && d >= l.ResetsAt.Sub(now) {
		return int64(d.Seconds()), false
	}
	return int64(d.Seconds()), true
}
