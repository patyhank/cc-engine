package council

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Completer runs one headless prompt through an agent CLI. In production it
// wraps Host.Agents().Complete; tests pass a scripted fake.
type Completer func(ctx context.Context, req extapi.CompleteRequest) (extapi.CompleteResponse, error)

// Config tunes the engine. Zero values take the defaults of withDefaults.
// It is also the shape of the extension's settings.
type Config struct {
	Chair          model.ModelRef   `json:"chair"`
	SeatModels     []model.ModelRef `json:"seatModels"`
	MaxRounds      int              `json:"rounds"`
	DeadlockRounds int              `json:"deadlockRounds"` // stalled rounds that count as a deadlock
	MinorThreshold int              `json:"minorThreshold"` // converged when majors == 0 and minors <= this
	MaxParallel    int              `json:"maxParallel"`
	CallTimeoutSec int              `json:"callTimeoutSec"`
	TokenBudget    int              `json:"tokenBudget"` // 0 = unlimited
	LateEntryTags  []string         `json:"lateEntryTags"`
	MaxSeats       int              `json:"maxSeats"`
	MaxBreakers    int              `json:"maxBreakers"`
	RetryBackoffMs int              `json:"retryBackoffMs"`
}

func (c Config) withDefaults() Config {
	if c.Chair == "" {
		c.Chair = "claude:opus"
	}
	if len(c.SeatModels) == 0 {
		c.SeatModels = []model.ModelRef{"claude:sonnet", "codex:", "grok:"}
	}
	if c.MaxRounds <= 0 {
		c.MaxRounds = 3
	}
	if c.DeadlockRounds <= 0 {
		c.DeadlockRounds = 2
	}
	if c.MinorThreshold < 0 {
		c.MinorThreshold = 0
	} else if c.MinorThreshold == 0 {
		c.MinorThreshold = 2
	}
	if c.MaxParallel <= 0 {
		c.MaxParallel = 4
	}
	if c.CallTimeoutSec <= 0 {
		c.CallTimeoutSec = 300
	}
	if len(c.LateEntryTags) == 0 {
		c.LateEntryTags = []string{"art", "copy", "brand"}
	}
	if c.MaxSeats <= 0 {
		c.MaxSeats = 8
	}
	if c.MaxBreakers <= 0 {
		c.MaxBreakers = 2
	}
	if c.RetryBackoffMs <= 0 {
		c.RetryBackoffMs = 2000
	}
	return c
}

// Engine runs one council. It is pure: all I/O goes through the Completer and
// the OnEvent/OnState callbacks.
type Engine struct {
	cfg      Config
	complete Completer

	// OnEvent and OnState are optional; they are called without the engine
	// lock held and may block briefly.
	OnEvent func(Event)
	OnState func(State)

	callTimeout time.Duration
	backoff     time.Duration

	mu        sync.Mutex
	st        *State
	grounding string
	rot       int
	allowed   []model.ModelRef
	cur       int // round being run, for usage accounting
}

// NewEngine builds an engine.
func NewEngine(cfg Config, c Completer) *Engine {
	cfg = cfg.withDefaults()
	return &Engine{
		cfg:         cfg,
		complete:    c,
		callTimeout: time.Duration(cfg.CallTimeoutSec) * time.Second,
		backoff:     time.Duration(cfg.RetryBackoffMs) * time.Millisecond,
	}
}

// Snapshot returns a deep copy of the current state.
func (e *Engine) Snapshot() State {
	e.mu.Lock()
	defer e.mu.Unlock()
	return cloneState(e.st)
}

func cloneState(s *State) State {
	if s == nil {
		return State{}
	}
	b, _ := json.Marshal(s)
	var c State
	_ = json.Unmarshal(b, &c)
	return c
}

// ---------------------------------------------------------------- plumbing

func (e *Engine) emit(ev Event) {
	ev.Time = time.Now()
	if e.OnEvent != nil {
		e.OnEvent(ev)
	}
}

func (e *Engine) publish() {
	e.mu.Lock()
	e.refreshLocked()
	snap := cloneState(e.st)
	e.mu.Unlock()
	if e.OnState != nil {
		e.OnState(snap)
	}
}

// refreshLocked recomputes derived fields.
func (e *Engine) refreshLocked() {
	st := e.st
	st.Updated = time.Now()
	for i := range st.Seats {
		s := &st.Seats[i]
		switch {
		case s.Retired:
			s.Status = SeatRetired
		case s.EntryRound > st.Round && st.Status != StatusDone:
			s.Status = SeatStandby
		default:
			s.Status = SeatActive
		}
	}
	st.Relations = ComputeRelations(st)
}

// ComputeRelations builds the "who challenged whom" edges.
func ComputeRelations(st *State) []Relation {
	type key struct{ from, to, kind string }
	cnt := map[key]int{}
	for _, i := range st.Issues {
		if i.Against != "" && i.Against != i.Seat {
			cnt[key{i.Seat, i.Against, "issue"}]++
		}
	}
	for _, r := range st.Rounds {
		for _, v := range r.Votes {
			for _, a := range v.Amendments {
				if a.Against != "" && a.Against != v.Seat {
					cnt[key{v.Seat, a.Against, "amendment"}]++
				}
			}
			if v.Vote == VoteReject {
				cnt[key{v.Seat, "chair", "reject"}]++
			}
		}
	}
	out := make([]Relation, 0, len(cnt))
	for k, n := range cnt {
		out = append(out, Relation{From: k.from, To: k.to, Kind: k.kind, Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.From != b.From {
			return a.From < b.From
		}
		if a.To != b.To {
			return a.To < b.To
		}
		return a.Kind < b.Kind
	})
	return out
}

func isRateLimit(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "rate limit") || strings.Contains(m, "429") || strings.Contains(m, "overloaded") || strings.Contains(m, "too many requests")
}

// call runs one completion with timeout, rate-limit backoff and accounting.
func (e *Engine) call(ctx context.Context, who string, req extapi.CompleteRequest) (string, error) {
	if e.overBudget() {
		return "", errBudget
	}
	req.ReadOnly = true
	req.JSON = true
	var resp extapi.CompleteResponse
	var err error
	start := time.Now()
	for attempt := 0; attempt < 3; attempt++ {
		cctx, cancel := context.WithTimeout(ctx, e.callTimeout)
		resp, err = e.complete(cctx, req)
		cancel()
		if err == nil || !isRateLimit(err) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(e.backoff << attempt):
		}
	}
	u := Usage{InputTokens: resp.Usage.InputTokens, OutputTokens: resp.Usage.OutputTokens, Calls: 1, Millis: time.Since(start).Milliseconds()}
	e.mu.Lock()
	e.st.Usage.add(u)
	su := e.st.SeatUsage[who]
	su.add(u)
	e.st.SeatUsage[who] = su
	if e.cur > 0 && e.cur <= len(e.st.Rounds) {
		e.st.Rounds[e.cur-1].Usage.add(u)
	}
	e.mu.Unlock()
	if err != nil {
		return "", err
	}
	return resp.Text, nil
}

var errBudget = errors.New("token budget exhausted")

func (e *Engine) overBudget() bool {
	if e.cfg.TokenBudget <= 0 {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.st.Usage.Total() >= e.cfg.TokenBudget
}

// callJSON runs a call and parses its reply with parse; on a malformed or
// invalid reply it asks once more with a repair prompt.
func callJSON[T any](e *Engine, ctx context.Context, who string, req extapi.CompleteRequest, schema string, parse func(string) (T, error)) (T, error) {
	var zero T
	text, err := e.call(ctx, who, req)
	if err != nil {
		return zero, err
	}
	v, perr := parse(text)
	if perr == nil {
		return v, nil
	}
	rep := req
	rep.Prompt = repairPrompt(req.Prompt, text, perr, schema)
	text, err = e.call(ctx, who, rep)
	if err != nil {
		return zero, fmt.Errorf("repair call failed (%v) after: %w", err, perr)
	}
	v, perr2 := parse(text)
	if perr2 != nil {
		return zero, fmt.Errorf("invalid reply after repair: %w", perr2)
	}
	return v, nil
}

func (e *Engine) parallel(n int, fn func(i int)) {
	sem := make(chan struct{}, e.cfg.MaxParallel)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(i)
		}(i)
	}
	wg.Wait()
}

func (e *Engine) allowedModels() []string {
	out := make([]string, len(e.allowed))
	for i, m := range e.allowed {
		out[i] = string(m)
	}
	return out
}

func (e *Engine) nextModel() model.ModelRef {
	m := e.allowed[e.rot%len(e.allowed)]
	e.rot++
	return m
}

func (e *Engine) pickModel(want string) model.ModelRef {
	for _, m := range e.allowed {
		if string(m) == want {
			return m
		}
	}
	return e.nextModel()
}

// ---------------------------------------------------------------- run

// Run executes the whole council. The returned state is the final one; the
// error is non-nil only when the council failed (state.Status is failed).
func (e *Engine) Run(ctx context.Context, p Problem) (State, error) {
	cfg := e.cfg
	maxRounds := p.MaxRounds
	if maxRounds <= 0 {
		maxRounds = cfg.MaxRounds
	}
	e.allowed = p.Models
	if len(e.allowed) == 0 {
		e.allowed = cfg.SeatModels
	}
	title := p.Title
	if title == "" {
		title = firstLine(p.Text, 60)
	}
	e.mu.Lock()
	e.grounding = p.Grounding
	e.st = &State{
		ID: "", Title: title, Problem: p.Text, Context: p.Context, Files: p.Files, Folders: p.Folders,
		Chair: cfg.Chair, Status: StatusPlanning, Phase: "plan", MaxRounds: maxRounds,
		Seats: []Seat{}, Issues: []Issue{}, Rounds: []Round{}, SeatUsage: map[string]Usage{},
		Budget: cfg.TokenBudget, Created: time.Now(),
	}
	e.mu.Unlock()
	e.publish()

	err := e.run(ctx, p)
	e.mu.Lock()
	switch {
	case err == nil:
		e.st.Status = StatusDone
	case errors.Is(err, errBudget):
		e.st.Status = StatusDone
		e.st.Outcome = OutcomeBudget
		err = nil
	case ctx.Err() != nil:
		e.st.Status = StatusStopped
		e.st.Outcome = OutcomeStopped
		e.st.Error = "stopped"
	default:
		e.st.Status = StatusFailed
		e.st.Outcome = OutcomeFailed
		e.st.Error = err.Error()
	}
	e.st.Phase = "done"
	if e.st.Final == "" {
		e.st.Final = e.fallbackFinalLocked()
	}
	e.st.Final = RenderFinal(e.st)
	e.mu.Unlock()
	e.publish()
	if err != nil {
		e.emit(Event{Kind: "error", Text: err.Error()})
	} else {
		e.emit(Event{Kind: "done", Text: e.Snapshot().Outcome})
	}
	return e.Snapshot(), err
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > n {
		s = string(r[:n]) + "..."
	}
	return s
}

func (e *Engine) run(ctx context.Context, p Problem) error {
	if err := e.planSeats(ctx, p); err != nil {
		return err
	}
	e.mu.Lock()
	e.st.Status = StatusRunning
	e.mu.Unlock()
	for r := 1; r <= e.st.MaxRounds; r++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.runRound(ctx, r, p); err != nil {
			return err
		}
		done, outcome := e.converged(r)
		if done {
			e.mu.Lock()
			e.st.Outcome = outcome
			e.mu.Unlock()
			return nil
		}
		if err := e.checkDeadlock(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) converged(r int) (bool, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	rd := e.st.Rounds[r-1]
	if rd.Majors == 0 && rd.Minors <= e.cfg.MinorThreshold {
		// A late seat that has not spoken yet must get its say first.
		for _, s := range e.st.Seats {
			if !s.Retired && s.EntryRound > r && r < e.st.MaxRounds {
				return false, ""
			}
		}
		return true, OutcomeConverged
	}
	if r >= e.st.MaxRounds {
		return true, OutcomeRoundLimit
	}
	return false, ""
}

// ---------------------------------------------------------------- seats

func (e *Engine) isSubjective(tags []string, id string) bool {
	for _, lt := range e.cfg.LateEntryTags {
		lt = strings.ToLower(lt)
		if id == lt {
			return true
		}
		for _, t := range tags {
			if strings.ToLower(t) == lt {
				return true
			}
		}
	}
	return false
}

func (e *Engine) planSeats(ctx context.Context, p Problem) error {
	var seats []Seat
	var agenda []string
	if len(p.Seats) > 0 {
		for _, s := range p.Seats {
			seats = append(seats, e.normalizeSeat(s, OriginUser))
		}
	} else {
		e.mu.Lock()
		stc := cloneState(e.st)
		e.mu.Unlock()
		req := extapi.CompleteRequest{Model: e.cfg.Chair, System: chairSystem(),
			Prompt: plannerPrompt(&stc, p.Grounding, e.allowedModels(), e.cfg.MaxSeats, e.cfg.LateEntryTags, stc.MaxRounds)}
		rep, err := callJSON(e, ctx, "chair", req, schemaPlanner, e.parsePlanner)
		if err != nil {
			return fmt.Errorf("plan seats: %w", err)
		}
		for _, ps := range rep.Seats {
			seats = append(seats, e.normalizeSeat(Seat{
				ID: ps.ID, Name: ps.Name, Stance: ps.Stance, Focus: ps.Focus, Boundaries: ps.Boundaries,
				EntryRound: ps.EntryRound, Model: model.ModelRef(ps.Model), Reason: ps.Reason, Tags: ps.Tags,
			}, OriginInitial, ps.EntryLocked))
		}
		agenda = rep.Agenda
		if p.Title == "" && strings.TrimSpace(rep.Title) != "" {
			e.mu.Lock()
			e.st.Title = rep.Title
			e.mu.Unlock()
		}
	}
	// someone must speak in round 1
	first := false
	for _, s := range seats {
		if s.EntryRound <= 1 {
			first = true
		}
	}
	if !first {
		seats[0].EntryRound = 1
	}
	e.mu.Lock()
	e.st.Seats = seats
	e.st.Agenda = agenda
	if len(p.Focus) > 0 {
		e.st.Agenda = p.Focus
	}
	e.mu.Unlock()
	e.publish()
	e.emit(Event{Kind: "seats", Data: seats})
	return nil
}

// normalizeSeat applies model assignment, the late-entry rule and clamps.
func (e *Engine) normalizeSeat(s Seat, origin string, locked ...bool) Seat {
	s.ID = slug(s.ID)
	if s.Name == "" {
		s.Name = s.ID
	}
	if s.Origin == "" {
		s.Origin = origin
	}
	s.Model = e.pickModel(string(s.Model))
	if s.EntryRound < 1 {
		s.EntryRound = 1
	}
	lock := len(locked) > 0 && locked[0]
	if !lock && s.Origin != OriginBreaker && s.EntryRound < 2 && e.isSubjective(s.Tags, s.ID) {
		s.EntryRound = 2
	}
	e.mu.Lock()
	if s.EntryRound > e.st.MaxRounds {
		s.EntryRound = e.st.MaxRounds
	}
	e.mu.Unlock()
	return s
}

// RetireSeat removes a seat from later rounds (user action).
func (e *Engine) RetireSeat(id string) bool {
	e.mu.Lock()
	ok := false
	for i := range e.st.Seats {
		if e.st.Seats[i].ID == id && !e.st.Seats[i].Retired {
			e.st.Seats[i].Retired = true
			ok = true
		}
	}
	e.mu.Unlock()
	if ok {
		e.publish()
		e.emit(Event{Kind: "seat.retired", Seat: id})
	}
	return ok
}

// AddSeat adds a user-defined seat; it speaks from the next round on.
func (e *Engine) AddSeat(s Seat) error {
	if len(s.Boundaries) == 0 || strings.TrimSpace(s.Stance) == "" || slug(s.ID) == "" {
		return errors.New("seat needs id, stance and boundaries")
	}
	e.mu.Lock()
	for _, x := range e.st.Seats {
		if x.ID == slug(s.ID) {
			e.mu.Unlock()
			return errors.New("duplicate seat id")
		}
	}
	e.mu.Unlock()
	s = e.normalizeSeat(s, OriginUser)
	e.mu.Lock()
	if s.EntryRound <= e.st.Round {
		s.EntryRound = e.st.Round + 1
	}
	if s.EntryRound > e.st.MaxRounds {
		s.EntryRound = e.st.MaxRounds
	}
	e.st.Seats = append(e.st.Seats, s)
	e.mu.Unlock()
	e.publish()
	e.emit(Event{Kind: "seats", Seat: s.ID, Data: []Seat{s}})
	return nil
}

func (e *Engine) speakers(r int) []Seat {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Seat
	for _, s := range e.st.Seats {
		if !s.Retired && s.EntryRound <= r {
			out = append(out, s)
		}
	}
	return out
}

func (e *Engine) seat(id string) (Seat, bool) {
	for _, s := range e.st.Seats {
		if s.ID == id {
			return s, true
		}
	}
	return Seat{}, false
}

// ---------------------------------------------------------------- round

func (e *Engine) focusFor(r int) string {
	ag := e.st.Agenda
	if len(ag) == 0 {
		return "全面審查問題、提出缺陷與改進"
	}
	if r-1 < len(ag) {
		return ag[r-1]
	}
	return ag[len(ag)-1]
}

func (e *Engine) setPhase(r int, phase string) {
	e.mu.Lock()
	e.st.Phase = phase
	e.st.Rounds[r-1].Phase = phase
	e.mu.Unlock()
	e.publish()
	e.emit(Event{Kind: "phase", Round: r, Phase: phase})
}

func (e *Engine) registerIssue(seat string, round int, ri rawIssue) string {
	// callers hold no lock
	e.mu.Lock()
	defer e.mu.Unlock()
	id := fmt.Sprintf("I%d", len(e.st.Issues)+1)
	is := Issue{ID: id, Seat: seat, Severity: ri.Severity, Area: ri.Area, Text: strings.TrimSpace(ri.Text),
		Evidence: strings.TrimSpace(ri.Evidence), Status: IssueOpen, Round: round, Against: strings.TrimSpace(ri.Against)}
	if is.Against != "" && is.Against != "chair" {
		if _, ok := e.seat(is.Against); !ok {
			is.Against = ""
		}
	}
	is.Unverified = strings.Contains(strings.ToUpper(ri.Text), "[UNVERIFIED]") || (ri.Verified != nil && !*ri.Verified)
	if is.Unverified && is.Evidence == "" && is.Severity == SevMajor {
		is.Severity = SevMinor
		is.Downgraded = true
	}
	e.st.Issues = append(e.st.Issues, is)
	return id
}

func (e *Engine) knownIssues() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := map[string]bool{}
	for _, i := range e.st.Issues {
		m[i.ID] = true
	}
	return m
}

func (e *Engine) lastFinal(r int) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := r - 2; i >= 0; i-- {
		if e.st.Rounds[i].Final != "" {
			return e.st.Rounds[i].Final
		}
	}
	return ""
}

func (e *Engine) runRound(ctx context.Context, r int, p Problem) error {
	spk := e.speakers(r)
	if len(spk) == 0 {
		return errors.New("no seat is present")
	}
	e.mu.Lock()
	e.st.Round = r
	e.cur = r
	rd := Round{N: r, Focus: e.focusFor(r), Phase: "opening", Openings: []Statement{}, Votes: []Vote{}}
	for _, s := range spk {
		rd.Speakers = append(rd.Speakers, s.ID)
	}
	e.st.Rounds = append(e.st.Rounds, rd)
	e.mu.Unlock()
	e.publish()
	e.emit(Event{Kind: "round.start", Round: r, Text: rd.Focus, Data: rd.Speakers})
	prev := e.lastFinal(r)
	grounding := p.Grounding

	// 1. openings, in parallel
	e.setPhase(r, "opening")
	stmts := make([]Statement, len(spk))
	raw := make([]openingReply, len(spk))
	e.parallel(len(spk), func(i int) {
		s := spk[i]
		e.mu.Lock()
		stc := cloneState(e.st)
		e.mu.Unlock()
		req := extapi.CompleteRequest{Model: s.Model, System: seatSystem(s), Prompt: openingPrompt(&stc, grounding, &stc.Rounds[r-1], s, prev)}
		rep, err := callJSON(e, ctx, s.ID, req, schemaOpening, parseOpening)
		if err != nil {
			stmts[i] = Statement{Seat: s.ID, Error: err.Error()}
			return
		}
		raw[i] = rep
		stmts[i] = Statement{Seat: s.ID, Proposal: rep.Proposal}
	})
	if err := e.abortCause(ctx, stmts); err != nil {
		return err
	}
	ok := 0
	for i := range stmts { // deterministic issue ids: seat order
		if stmts[i].Error != "" {
			continue
		}
		ok++
		for _, ri := range raw[i].Issues {
			stmts[i].Issues = append(stmts[i].Issues, e.registerIssue(stmts[i].Seat, r, ri))
		}
	}
	e.mu.Lock()
	e.st.Rounds[r-1].Openings = stmts
	e.mu.Unlock()
	e.publish()
	for _, s := range stmts {
		e.emit(Event{Kind: "statement", Round: r, Seat: s.Seat, Text: s.Proposal, Data: s})
	}
	if ok == 0 {
		return fmt.Errorf("round %d: every seat failed: %s", r, stmts[0].Error)
	}

	// 2. chair draft
	e.setPhase(r, "draft")
	e.mu.Lock()
	stc := cloneState(e.st)
	e.mu.Unlock()
	req := extapi.CompleteRequest{Model: e.cfg.Chair, System: chairSystem(), Prompt: draftPrompt(&stc, grounding, &stc.Rounds[r-1], prev)}
	dr, err := callJSON(e, ctx, "chair", req, schemaDraft, parseDraft(e.knownIssues()))
	if err != nil {
		return fmt.Errorf("round %d draft: %w", r, err)
	}
	e.applyDraft(r, dr)
	e.publish()
	e.emit(Event{Kind: "draft", Round: r, Text: dr.Draft})

	// 3. votes + amendments
	e.setPhase(r, "vote")
	votes := make([]Vote, len(spk))
	vrep := make([]voteReply, len(spk))
	known := e.knownIssues()
	e.parallel(len(spk), func(i int) {
		s := spk[i]
		e.mu.Lock()
		stc := cloneState(e.st)
		e.mu.Unlock()
		req := extapi.CompleteRequest{Model: s.Model, System: seatSystem(s), Prompt: votePrompt(&stc, grounding, &stc.Rounds[r-1], s)}
		rep, err := callJSON(e, ctx, s.ID, req, schemaVote, parseVote(known))
		if err != nil {
			votes[i] = Vote{Seat: s.ID, Error: err.Error()}
			return
		}
		vrep[i] = rep
		votes[i] = Vote{Seat: s.ID, Vote: rep.Vote, Reason: rep.Reason, Amendments: rep.Amendments, Standing: rep.Standing, Resolved: rep.Resolved}
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.overBudget() {
		return errBudget
	}
	for i := range votes {
		if votes[i].Error != "" {
			continue
		}
		for _, ri := range vrep[i].NewIssues {
			e.registerIssue(votes[i].Seat, r, ri)
		}
	}
	e.applyVotes(r, votes, known)
	e.publish()
	for _, v := range votes {
		e.emit(Event{Kind: "vote", Round: r, Seat: v.Seat, Text: v.Vote, Data: v})
	}

	// 4. chair final
	e.setPhase(r, "final")
	e.mu.Lock()
	stc = cloneState(e.st)
	e.mu.Unlock()
	req = extapi.CompleteRequest{Model: e.cfg.Chair, System: chairSystem(), Prompt: finalPrompt(&stc, grounding, &stc.Rounds[r-1])}
	fr, err := callJSON(e, ctx, "chair", req, schemaFinal, parseFinal(e.knownIssues()))
	if err != nil {
		return fmt.Errorf("round %d final: %w", r, err)
	}
	e.applyFinal(r, fr)
	e.setPhase(r, "done")
	rd2 := e.Snapshot().Rounds[r-1]
	e.emit(Event{Kind: "round.end", Round: r, Text: fr.Summary, Data: rd2})
	return nil
}

// abortCause stops the council on cancellation or an exhausted budget.
func (e *Engine) abortCause(ctx context.Context, stmts []Statement) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.overBudget() {
		return errBudget
	}
	return nil
}

func (e *Engine) issueByID(id string) *Issue {
	for i := range e.st.Issues {
		if e.st.Issues[i].ID == id {
			return &e.st.Issues[i]
		}
	}
	return nil
}

// setStatus enforces the resolved-round bookkeeping.
func setStatus(is *Issue, status string, round int) {
	if status == "" || is.Status == status {
		return
	}
	is.Status = status
	if status == IssueResolved {
		is.ResolvedRound = round
	} else {
		is.ResolvedRound = 0
	}
}

// setSeverity keeps the anti-hallucination rule: an unverified claim without
// evidence can never be raised to major.
func setSeverity(is *Issue, sev string) {
	if sev == "" || sev == is.Severity {
		return
	}
	if sev == SevMajor && is.Unverified && is.Evidence == "" {
		return
	}
	is.Severity = sev
}

func (e *Engine) applyDraft(r int, dr draftReply) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, m := range dr.Merges {
		if is := e.issueByID(m.ID); is != nil {
			is.MergedInto = m.Into
			setStatus(is, IssueResolved, r)
		}
	}
	for _, u := range dr.Issues {
		if is := e.issueByID(u.ID); is != nil {
			setSeverity(is, u.Severity)
			if u.Text != "" {
				is.Text = u.Text
			}
			setStatus(is, u.Status, r)
		}
	}
	e.st.Rounds[r-1].Draft = dr.Draft
}

// applyVotes tallies the votes and derives issue status from the standing /
// resolved lists. Only issues that existed before this round's votes are
// touched (known).
func (e *Engine) applyVotes(r int, votes []Vote, known map[string]bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	rd := &e.st.Rounds[r-1]
	rd.Votes = votes
	valid := 0
	standing := map[string]int{}
	resolved := map[string]int{}
	for _, v := range votes {
		if v.Error != "" {
			continue
		}
		valid++
		switch v.Vote {
		case VoteApprove:
			rd.Approve++
		case VoteAmend:
			rd.Amend++
		case VoteReject:
			rd.Reject++
		}
		for _, id := range v.Standing {
			standing[id]++
		}
		for _, id := range v.Resolved {
			resolved[id]++
		}
	}
	if valid == 0 {
		return
	}
	for i := range e.st.Issues {
		is := &e.st.Issues[i]
		if !known[is.ID] || is.MergedInto != "" || is.Status == IssueResolved {
			continue
		}
		s, rv := standing[is.ID], resolved[is.ID]
		switch {
		case s == 0:
			setStatus(is, IssueResolved, r)
		case rv > 0:
			setStatus(is, IssueDisputed, r)
		default:
			setStatus(is, IssueOpen, r)
		}
	}
}

func (e *Engine) applyFinal(r int, fr finalReply) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, u := range fr.Issues {
		if is := e.issueByID(u.ID); is != nil {
			setSeverity(is, u.Severity)
			setStatus(is, u.Status, r)
		}
	}
	rd := &e.st.Rounds[r-1]
	rd.Final = fr.Final
	rd.Summary = fr.Summary
	rd.Majors, rd.Minors = countOpen(e.st.Issues)
	e.st.Final = fr.Final
}

func countOpen(issues []Issue) (majors, minors int) {
	for _, i := range issues {
		if i.Status == IssueResolved || i.MergedInto != "" {
			continue
		}
		if i.Severity == SevMajor {
			majors++
		} else {
			minors++
		}
	}
	return
}

// ---------------------------------------------------------------- deadlock

// detectDeadlock reports whether the last window completed rounds (all with
// N >= since) show no decrease in major issues: the series is non-decreasing
// and still above zero. A reject majority in the last round also counts.
func detectDeadlock(rounds []Round, window, since int) bool {
	if len(rounds) == 0 {
		return false
	}
	last := rounds[len(rounds)-1]
	if last.Majors == 0 {
		return false
	}
	if voters := last.Approve + last.Amend + last.Reject; voters > 0 && last.Reject*2 > voters {
		return true
	}
	if len(rounds) < window {
		return false
	}
	w := rounds[len(rounds)-window:]
	for i, rd := range w {
		if rd.N < since {
			return false
		}
		if i > 0 && rd.Majors < w[i-1].Majors {
			return false
		}
	}
	return true
}

func (e *Engine) checkDeadlock(ctx context.Context, r int) error {
	e.mu.Lock()
	rounds := append([]Round(nil), e.st.Rounds...)
	since := e.st.LastBreak
	canAdd := r < e.st.MaxRounds && e.st.Breakers < e.cfg.MaxBreakers && len(e.st.Seats) < e.cfg.MaxSeats+e.cfg.MaxBreakers
	e.mu.Unlock()
	if !detectDeadlock(rounds, e.cfg.DeadlockRounds, since) {
		return nil
	}
	e.mu.Lock()
	e.st.Rounds[r-1].Deadlocked = true
	e.mu.Unlock()
	e.emit(Event{Kind: "deadlock", Round: r})
	if !canAdd {
		e.publish()
		return nil
	}
	seat := e.makeBreaker(ctx, r)
	e.mu.Lock()
	e.st.Seats = append(e.st.Seats, seat)
	e.st.Breakers++
	e.st.LastBreak = seat.EntryRound
	e.st.Rounds[r-1].Breaker = seat.ID
	e.mu.Unlock()
	e.publish()
	e.emit(Event{Kind: "breaker", Round: r, Seat: seat.ID, Text: seat.Reason, Data: seat})
	return nil
}

func (e *Engine) makeBreaker(ctx context.Context, r int) Seat {
	e.mu.Lock()
	stc := cloneState(e.st)
	n := stc.Breakers + 1
	e.mu.Unlock()
	req := extapi.CompleteRequest{Model: e.cfg.Chair, System: chairSystem(), Prompt: breakerPrompt(&stc, e.grounding, e.allowedModels())}
	var s Seat
	rep, err := callJSON(e, ctx, "chair", req, schemaBreaker, parseBreaker)
	if err == nil {
		ps := rep.Seat
		s = Seat{ID: ps.ID, Name: ps.Name, Stance: ps.Stance, Focus: ps.Focus, Boundaries: ps.Boundaries, Model: model.ModelRef(ps.Model), Reason: ps.Reason}
	} else {
		s = Seat{ID: fmt.Sprintf("outsider-%d", n), Name: "外部視角", Reason: "議會膠著；主席未能產生席次，使用預設外部視角。",
			Stance:     "A fresh outside reviewer with no stake in earlier positions; challenge the shared assumptions.",
			Boundaries: []string{"Use only the given material; never invent facts."}}
	}
	// avoid id collisions
	base := s.ID
	for i := 2; ; i++ {
		e.mu.Lock()
		_, taken := e.seat(s.ID)
		e.mu.Unlock()
		if !taken {
			break
		}
		s.ID = fmt.Sprintf("%s-%d", base, i)
	}
	s.Origin = OriginBreaker
	s.Model = e.pickModel(string(s.Model))
	if s.Reason == "" {
		s.Reason = "議會膠著，導入外部視角。"
	}
	s.EntryRound = r + 1
	return s
}

// ---------------------------------------------------------------- output

func (e *Engine) fallbackFinalLocked() string {
	for i := len(e.st.Rounds) - 1; i >= 0; i-- {
		if e.st.Rounds[i].Final != "" {
			return e.st.Rounds[i].Final
		}
		if e.st.Rounds[i].Draft != "" {
			return e.st.Rounds[i].Draft
		}
	}
	return ""
}

// RenderFinal builds final.md from the state: the chair's final text, the
// outcome, remaining issues, the ledger and the convergence series.
func RenderFinal(st *State) string {
	body := st.Final
	if i := strings.Index(body, "\n---\n<!-- council-report -->"); i >= 0 {
		body = body[:i]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# 議會報告：%s\n\n", st.Title)
	fmt.Fprintf(&b, "- 結果：%s（%d 輪，上限 %d）\n", outcomeText(st), len(st.Rounds), st.MaxRounds)
	fmt.Fprintf(&b, "- 用量：%d tokens（輸入 %d / 輸出 %d），%d 次呼叫\n", st.Usage.Total(), st.Usage.InputTokens, st.Usage.OutputTokens, st.Usage.Calls)
	if st.Error != "" {
		fmt.Fprintf(&b, "- 錯誤：%s\n", st.Error)
	}
	b.WriteString("\n## 定稿\n\n")
	if strings.TrimSpace(body) == "" {
		b.WriteString("（沒有產出定稿）\n")
	} else {
		b.WriteString(strings.TrimSpace(body) + "\n")
	}
	b.WriteString("\n---\n<!-- council-report -->\n")
	var open []Issue
	for _, i := range st.Issues {
		if i.Status != IssueResolved && i.MergedInto == "" {
			open = append(open, i)
		}
	}
	b.WriteString("\n## 尚未解決的問題\n\n")
	if len(open) == 0 {
		b.WriteString("無。\n")
	}
	for _, i := range open {
		fmt.Fprintf(&b, "- %s [%s/%s] %s（%s）%s\n", i.ID, i.Severity, i.Status, i.Text, i.Seat, unverifiedMark(i))
	}
	b.WriteString("\n## 收斂\n\n| 輪 | 焦點 | major | minor | 贊成/修正/反對 |\n|---|---|---|---|---|\n")
	for _, r := range st.Rounds {
		fmt.Fprintf(&b, "| R%d | %s | %d | %d | %d/%d/%d |\n", r.N, strings.ReplaceAll(r.Focus, "|", "/"), r.Majors, r.Minors, r.Approve, r.Amend, r.Reject)
	}
	b.WriteString("\n## 席次\n\n")
	for _, s := range st.Seats {
		tag := ""
		if s.Origin == OriginBreaker {
			tag = "（破局導入）"
		}
		fmt.Fprintf(&b, "- %s · %s · 進場 R%d · %s%s\n", s.Name, s.Model, s.EntryRound, s.Stance, tag)
	}
	b.WriteString("\n## 問題清單\n\n")
	for _, i := range st.Issues {
		extra := ""
		if i.MergedInto != "" {
			extra = " → " + i.MergedInto
		} else if i.ResolvedRound > 0 {
			extra = fmt.Sprintf(" · R%d 解決", i.ResolvedRound)
		}
		fmt.Fprintf(&b, "- %s [%s/%s] R%d %s：%s%s%s\n", i.ID, i.Severity, i.Status, i.Round, i.Seat, i.Text, extra, unverifiedMark(i))
	}
	return b.String()
}

func unverifiedMark(i Issue) string {
	switch {
	case i.Downgraded:
		return " [UNVERIFIED，已降級]"
	case i.Unverified:
		return " [UNVERIFIED]"
	}
	return ""
}

func outcomeText(st *State) string {
	switch st.Outcome {
	case OutcomeConverged:
		return "已收斂"
	case OutcomeRoundLimit:
		return "達輪數上限"
	case OutcomeBudget:
		return "token 預算用盡，提前結束"
	case OutcomeStopped:
		return "已中止"
	case OutcomeFailed:
		return "失敗"
	}
	return st.Status
}
