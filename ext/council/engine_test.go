package council

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ---- scripted fake completer

type scn struct {
	mu   sync.Mutex
	reqs []extapi.CompleteRequest

	planner string
	// issues returns the issues a seat raises in its opening.
	issues func(r int, seat string) []map[string]any
	// standing returns the ids a seat says still hold, given the ids listed in its prompt.
	standing func(r int, seat string, listed []string) []string
	vote     func(r int, seat string) string
	// override can replace any reply; kind is "opening", "repair:opening", ...
	override func(kind, seat string, r int, call int) (reply string, handled bool, err error)
	tokens   int
	counts   map[string]int
	inflight int32
	maxFly   int32
	delay    time.Duration
}

var (
	roundRe = regexp.MustCompile(`Round (\d+)`)
	seatRe  = regexp.MustCompile(`(?m)^Seat: ([a-z0-9-]+)`)
	idRe    = regexp.MustCompile(`(?m)^(I\d+) \[`)
)

func kindOf(prompt string) string {
	line, _, _ := strings.Cut(prompt, "\n")
	k := strings.TrimSuffix(strings.TrimPrefix(line, "[[CCE:"), "]]")
	if k == "repair" {
		for _, t := range []string{"planner", "opening", "draft", "vote", "final", "breaker"} {
			if strings.Contains(prompt, "[[CCE:"+t+"]]") {
				return "repair:" + t
			}
		}
	}
	return k
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func (s *scn) Complete(ctx context.Context, req extapi.CompleteRequest) (extapi.CompleteResponse, error) {
	cur := atomic.AddInt32(&s.inflight, 1)
	for {
		m := atomic.LoadInt32(&s.maxFly)
		if cur <= m || atomic.CompareAndSwapInt32(&s.maxFly, m, cur) {
			break
		}
	}
	defer atomic.AddInt32(&s.inflight, -1)
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return extapi.CompleteResponse{}, ctx.Err()
		}
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	kind := kindOf(req.Prompt)
	seat := ""
	if m := seatRe.FindStringSubmatch(req.Prompt); m != nil {
		seat = m[1]
	}
	r := 1
	if m := roundRe.FindStringSubmatch(req.Prompt); m != nil {
		r, _ = strconv.Atoi(m[1])
	}
	if s.counts == nil {
		s.counts = map[string]int{}
	}
	s.counts[kind+"/"+seat]++
	n := s.counts[kind+"/"+seat]
	s.mu.Unlock()
	usage := extapi.Usage{InputTokens: s.tokens, OutputTokens: s.tokens / 2}
	if s.override != nil {
		if rep, ok, err := s.override(kind, seat, r, n); ok {
			return extapi.CompleteResponse{Text: rep, Usage: usage}, err
		}
	}
	kind = strings.TrimPrefix(kind, "repair:")
	var listed []string
	for _, m := range idRe.FindAllStringSubmatch(req.Prompt, -1) {
		listed = append(listed, m[1])
	}
	var out string
	switch kind {
	case "planner":
		out = s.planner
	case "opening":
		is := []map[string]any{}
		if s.issues != nil {
			is = s.issues(r, seat)
		}
		out = mustJSON(map[string]any{"proposal": fmt.Sprintf("%s proposal r%d", seat, r), "issues": is})
	case "draft":
		out = mustJSON(map[string]any{"draft": fmt.Sprintf("draft v%d", r), "issues": []any{}, "merges": []any{}})
	case "vote":
		v := "approve_with_amendments"
		if s.vote != nil {
			v = s.vote(r, seat)
		}
		st := []string{}
		if s.standing != nil {
			st = s.standing(r, seat, listed)
		}
		out = mustJSON(map[string]any{"vote": v, "reason": "because", "amendments": []any{}, "standing_issues": st, "resolved_issues": []any{}, "new_issues": []any{}})
	case "final":
		out = mustJSON(map[string]any{"final": fmt.Sprintf("final r%d", r), "issues": []any{}, "summary": "ok"})
	case "breaker":
		out = mustJSON(map[string]any{"seat": map[string]any{"id": "outsider", "name": "Outsider", "stance": "fresh eyes", "boundaries": []string{"no invented facts"}, "model": "grok:", "reason": "break the deadlock"}})
	default:
		return extapi.CompleteResponse{}, fmt.Errorf("unexpected kind %q", kind)
	}
	return extapi.CompleteResponse{Text: out, Usage: usage}, nil
}

func (s *scn) requests(kind string) []extapi.CompleteRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []extapi.CompleteRequest
	for _, r := range s.reqs {
		if kindOf(r.Prompt) == kind {
			out = append(out, r)
		}
	}
	return out
}

func seatsJSON(seats ...map[string]any) string {
	return mustJSON(map[string]any{"title": "Test council", "seats": seats, "agenda": []string{"core rules", "edge cases", "polish"}})
}

func mkSeat(id string, entry int, tags ...string) map[string]any {
	return map[string]any{"id": id, "name": strings.ToUpper(id), "stance": "stance of " + id, "focus": []string{"lens"},
		"boundaries": []string{"LOCK-" + id + ": use existing data only"}, "entry_round": entry, "tags": tags, "model": "claude:sonnet", "reason": "because " + id}
}

func newTestEngine(s *scn, cfg Config) *Engine {
	cfg.RetryBackoffMs = 1
	e := NewEngine(cfg, s.Complete)
	return e
}

func runProblem(t *testing.T, e *Engine, p Problem) State {
	t.Helper()
	if p.Text == "" {
		p.Text = "Should we ship the tutorial?"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st, err := e.Run(ctx, p)
	if err != nil {
		t.Fatalf("run: %v (state error %q)", err, st.Error)
	}
	return st
}

func major(text string) map[string]any {
	return map[string]any{"severity": "major", "area": "rules", "text": text, "evidence": "quoted from the problem", "verified": true}
}

func ids(st State) []string {
	var o []string
	for _, i := range st.Issues {
		o = append(o, i.ID)
	}
	return o
}

// ---- tests

func TestConvergesWhenMajorsReachZero(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues: func(r int, seat string) []map[string]any {
			if r == 1 && seat == "alpha" {
				return []map[string]any{major("rules contradict"), {"severity": "minor", "text": "wording", "verified": true, "evidence": "x"}}
			}
			return nil
		},
		// round 1: everyone says both still hold; round 2: nothing holds
		standing: func(r int, seat string, listed []string) []string {
			if r == 1 {
				return listed
			}
			return nil
		},
		tokens: 100,
	}
	e := newTestEngine(s, Config{})
	st := runProblem(t, e, Problem{})
	if st.Outcome != OutcomeConverged || st.Status != StatusDone {
		t.Fatalf("outcome %q status %q, want converged/done", st.Outcome, st.Status)
	}
	if len(st.Rounds) != 2 {
		t.Fatalf("rounds = %d, want 2", len(st.Rounds))
	}
	if st.Rounds[0].Majors != 1 || st.Rounds[0].Minors != 1 || st.Rounds[1].Majors != 0 || st.Rounds[1].Minors != 0 {
		t.Fatalf("series r1=%d/%d r2=%d/%d, want 1/1 then 0/0", st.Rounds[0].Majors, st.Rounds[0].Minors, st.Rounds[1].Majors, st.Rounds[1].Minors)
	}
	for _, i := range st.Issues {
		if i.Status != IssueResolved || i.ResolvedRound != 2 {
			t.Fatalf("issue %+v should be resolved in round 2", i)
		}
	}
	if st.Rounds[0].Focus != "core rules" || st.Rounds[1].Focus != "edge cases" {
		t.Fatalf("per-round focus not applied: %q / %q", st.Rounds[0].Focus, st.Rounds[1].Focus)
	}
	if !strings.Contains(st.Final, "final r2") || !strings.Contains(st.Final, "已收斂") {
		t.Fatalf("final report missing content:\n%s", st.Final)
	}
	if st.Usage.Calls == 0 || st.Usage.Total() == 0 || st.SeatUsage["alpha"].Calls == 0 || st.SeatUsage["chair"].Calls == 0 {
		t.Fatalf("usage not accounted: %+v %+v", st.Usage, st.SeatUsage)
	}
	if st.Rounds[0].Usage.Calls == 0 {
		t.Fatal("per-round usage missing")
	}
}

func TestRoundLimitStopsWithOpenIssues(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues: func(r int, seat string) []map[string]any {
			return []map[string]any{major(fmt.Sprintf("%s r%d", seat, r))}
		},
		standing: func(r int, seat string, listed []string) []string { return listed },
	}
	// two rounds only; majors grow, so deadlock logic would fire but there is no round left
	st := runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 2})
	if st.Outcome != OutcomeRoundLimit || len(st.Rounds) != 2 {
		t.Fatalf("outcome %q rounds %d", st.Outcome, len(st.Rounds))
	}
	if st.Breakers != 0 {
		t.Fatal("no breaker should be added on the last round")
	}
}

func TestDeadlockAddsBreakerSeat(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues: func(r int, seat string) []map[string]any {
			return []map[string]any{major(fmt.Sprintf("%s r%d", seat, r))}
		},
		standing: func(r int, seat string, listed []string) []string { return listed },
	}
	e := newTestEngine(s, Config{})
	var events []string
	var emu sync.Mutex
	e.OnEvent = func(ev Event) { emu.Lock(); events = append(events, ev.Kind); emu.Unlock() }
	st := runProblem(t, e, Problem{MaxRounds: 4})
	if !st.Rounds[1].Deadlocked || st.Rounds[1].Breaker != "outsider" {
		t.Fatalf("round 2 should deadlock and add the breaker: %+v", st.Rounds[1])
	}
	if st.Rounds[0].Deadlocked {
		t.Fatal("round 1 must not deadlock (majors 2 -> 2 needs two rounds)")
	}
	var br *Seat
	for i := range st.Seats {
		if st.Seats[i].ID == "outsider" {
			br = &st.Seats[i]
		}
	}
	if br == nil || br.Origin != OriginBreaker || br.EntryRound != 3 || br.Reason == "" {
		t.Fatalf("breaker seat wrong: %+v", br)
	}
	found := false
	for _, id := range st.Rounds[2].Speakers {
		if id == "outsider" {
			found = true
		}
	}
	if !found {
		t.Fatalf("breaker did not speak in round 3: %v", st.Rounds[2].Speakers)
	}
	for _, id := range st.Rounds[1].Speakers {
		if id == "outsider" {
			t.Fatal("breaker spoke before its entry round")
		}
	}
	if got := len(s.requests("breaker")); got != 1 {
		t.Fatalf("breaker prompts = %d, want 1", got)
	}
	// right after the breaker entered, the window restarts: no immediate second deadlock in round 3
	if st.Rounds[2].Deadlocked {
		t.Fatal("round 3 must not deadlock again right after the breaker entered")
	}
	emu.Lock()
	defer emu.Unlock()
	if !contains(events, "deadlock") || !contains(events, "breaker") {
		t.Fatalf("events missing deadlock/breaker: %v", events)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestDetectDeadlockRules(t *testing.T) {
	mk := func(maj ...int) []Round {
		var rs []Round
		for i, m := range maj {
			rs = append(rs, Round{N: i + 1, Majors: m, Approve: 2})
		}
		return rs
	}
	cases := []struct {
		name  string
		r     []Round
		since int
		want  bool
	}{
		{"one round never", mk(3), 0, false},
		{"flat for two rounds", mk(3, 3), 0, true},
		{"rising", mk(2, 4), 0, true},
		{"falling", mk(4, 2), 0, false},
		{"fell then flat", mk(5, 3, 3), 0, true},
		{"zero majors never", mk(0, 0), 0, false},
		{"window before breaker ignored", mk(3, 3), 2, false},
	}
	for _, c := range cases {
		if got := detectDeadlock(c.r, 2, c.since); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	rs := mk(4)
	rs[0].Reject, rs[0].Approve = 3, 1
	if !detectDeadlock(rs, 2, 0) {
		t.Error("reject majority must count as deadlock")
	}
}

func TestLateEntryForSubjectiveSeats(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("rules", 1), mkSeat("painter", 1, "art"), mkSeat("critic", 1, "art")),
		issues:  func(r int, seat string) []map[string]any { return nil },
	}
	// critic is an art seat too, but the planner explicitly locks round 1.
	var sj map[string]any
	_ = json.Unmarshal([]byte(s.planner), &sj)
	sj["seats"].([]any)[2].(map[string]any)["entry_locked"] = true
	s.planner = mustJSON(sj)

	e := newTestEngine(s, Config{})
	st := runProblem(t, e, Problem{MaxRounds: 3})
	entry := map[string]int{}
	for _, x := range st.Seats {
		entry[x.ID] = x.EntryRound
	}
	if entry["rules"] != 1 || entry["painter"] != 2 || entry["critic"] != 1 {
		t.Fatalf("entry rounds = %v, want rules 1, painter 2 (late rule), critic 1 (locked)", entry)
	}
	if contains(st.Rounds[0].Speakers, "painter") || !contains(st.Rounds[0].Speakers, "critic") {
		t.Fatalf("round 1 speakers = %v", st.Rounds[0].Speakers)
	}
	// nothing is wrong after round 1, but the late seat has not spoken: the council must go on
	if len(st.Rounds) < 2 || !contains(st.Rounds[1].Speakers, "painter") {
		t.Fatalf("late seat never entered; rounds=%d", len(st.Rounds))
	}
	if got := s.counts["opening/painter"]; got == 0 {
		t.Fatal("painter never gave an opening")
	}
	// standby status while waiting
	e2 := newTestEngine(&scn{planner: s.planner}, Config{})
	e2.st = &State{MaxRounds: 3, Round: 1, Status: StatusRunning, Seats: []Seat{{ID: "p", EntryRound: 2}, {ID: "q", EntryRound: 1}, {ID: "r", EntryRound: 1, Retired: true}}}
	e2.mu.Lock()
	e2.refreshLocked()
	got := []string{e2.st.Seats[0].Status, e2.st.Seats[1].Status, e2.st.Seats[2].Status}
	e2.mu.Unlock()
	if strings.Join(got, ",") != "standby,active,retired" {
		t.Fatalf("seat statuses = %v", got)
	}
}

func TestBoundaryLocksAndAntiHallucinationInPrompts(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues:  func(r int, seat string) []map[string]any { return nil },
	}
	runProblem(t, newTestEngine(s, Config{}), Problem{Grounding: "### data.md\nthe only truth"})
	for _, kind := range []string{"opening", "vote"} {
		reqs := s.requests(kind)
		if len(reqs) == 0 {
			t.Fatalf("no %s requests", kind)
		}
		for _, r := range reqs {
			seat := seatRe.FindStringSubmatch(r.Prompt)[1]
			if !strings.Contains(r.System, "LOCK-"+seat+": use existing data only") {
				t.Errorf("%s prompt of %s lacks its boundary lock:\n%s", kind, seat, r.System)
			}
			if strings.Contains(r.System, "LOCK-"+map[string]string{"alpha": "beta", "beta": "alpha"}[seat]) {
				t.Errorf("%s of %s leaked the other seat's lock", kind, seat)
			}
			if !strings.Contains(r.System, "[UNVERIFIED]") || !strings.Contains(r.System, "BOUNDARY LOCKS") {
				t.Errorf("anti-hallucination text missing for %s", seat)
			}
			if !strings.Contains(r.Prompt, "the only truth") {
				t.Errorf("grounding missing from %s prompt", kind)
			}
			if !r.ReadOnly || !r.JSON || r.Dir != "" {
				t.Errorf("request must be read-only JSON in a temp dir: %+v", r)
			}
		}
	}
	if len(s.requests("planner")) != 1 || !strings.Contains(s.requests("planner")[0].Prompt, "claude:sonnet") {
		t.Fatal("planner prompt should list the allowed models")
	}
}

func TestRepairRetryOnMalformedReply(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		override: func(kind, seat string, r int, call int) (string, bool, error) {
			if kind == "opening" && seat == "alpha" {
				return "I think the tutorial is fine, no JSON here", true, nil
			}
			if kind == "vote" && seat == "beta" && r == 1 && call == 1 {
				return `{"vote":"maybe"}`, true, nil // invalid enum -> repair
			}
			return "", false, nil
		},
	}
	st := runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 1})
	if got := len(s.requests("repair:opening")); got != 1 {
		t.Fatalf("opening repair calls = %d, want 1", got)
	}
	rp := s.requests("repair:opening")[0].Prompt
	if !strings.Contains(rp, "no JSON") || !strings.Contains(rp, "rejected") {
		t.Fatalf("repair prompt should quote the problem: %s", rp)
	}
	if len(s.requests("repair:vote")) != 1 {
		t.Fatalf("vote repair calls = %d, want 1", len(s.requests("repair:vote")))
	}
	// alpha: first reply bad, repair reply (kind "repair:opening" is not overridden) is valid
	for _, o := range st.Rounds[0].Openings {
		if o.Error != "" {
			t.Fatalf("opening of %s failed despite repair: %s", o.Seat, o.Error)
		}
	}
	if st.Rounds[0].Votes[1].Vote == "" || st.Rounds[0].Votes[1].Error != "" {
		t.Fatalf("beta's vote should be valid after repair: %+v", st.Rounds[0].Votes[1])
	}
}

func TestSeatFailsAfterRepairRoundContinues(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		override: func(kind, seat string, r int, call int) (string, bool, error) {
			if strings.HasSuffix(kind, "opening") && seat == "alpha" {
				return "not json at all", true, nil
			}
			return "", false, nil
		},
	}
	st := runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 1})
	if st.Rounds[0].Openings[0].Error == "" || st.Rounds[0].Openings[1].Error != "" {
		t.Fatalf("expected only alpha to fail: %+v", st.Rounds[0].Openings)
	}
	if got := s.counts["opening/alpha"] + s.counts["repair:opening/alpha"]; got != 2 {
		t.Fatalf("alpha got %d calls, want exactly 1 try + 1 repair", got)
	}
	if st.Status != StatusDone {
		t.Fatalf("status %q", st.Status)
	}
}

func TestChairDraftWithUnknownIssueIdIsRepaired(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues:  func(r int, seat string) []map[string]any { return []map[string]any{major("x")} },
		override: func(kind, seat string, r int, call int) (string, bool, error) {
			if kind == "draft" {
				return `{"draft":"d","issues":[{"id":"I99","severity":"minor"}]}`, true, nil
			}
			return "", false, nil
		},
	}
	runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 1})
	if len(s.requests("repair:draft")) != 1 {
		t.Fatalf("draft repair calls = %d", len(s.requests("repair:draft")))
	}
}

func TestPlannerValidationRepairsMissingBoundaries(t *testing.T) {
	bad := mkSeat("alpha", 1)
	delete(bad, "boundaries")
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		override: func(kind, seat string, r int, call int) (string, bool, error) {
			if kind == "planner" {
				return seatsJSON(bad, mkSeat("beta", 1)), true, nil
			}
			return "", false, nil
		},
	}
	st := runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 1})
	if len(s.requests("repair:planner")) != 1 || !strings.Contains(s.requests("repair:planner")[0].Prompt, "boundar") {
		t.Fatal("planner should be repaired with a boundaries message")
	}
	if len(st.Seats) != 2 {
		t.Fatalf("seats %d", len(st.Seats))
	}
}

func TestSeatModelsAssignedFromAllowedList(t *testing.T) {
	p := mkSeat("alpha", 1)
	p["model"] = "claude:opus" // not allowed for this council
	q := mkSeat("beta", 1)
	q["model"] = "codex:gpt-5"
	s := &scn{planner: seatsJSON(p, q, mkSeat("gamma", 1))}
	st := runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 1, Models: []model.ModelRef{"codex:gpt-5", "grok:"}})
	for _, x := range st.Seats {
		if x.Model != "codex:gpt-5" && x.Model != "grok:" {
			t.Errorf("seat %s has disallowed model %s", x.ID, x.Model)
		}
	}
	if st.Seats[1].Model != "codex:gpt-5" {
		t.Errorf("an allowed planner choice should be kept, got %s", st.Seats[1].Model)
	}
	// seats are called with their own model, chair with the chair model
	for _, r := range s.requests("opening") {
		if r.Model == "claude:opus" {
			t.Error("a seat used the chair model")
		}
	}
	if s.requests("planner")[0].Model != "claude:opus" {
		t.Error("planner must use the chair model")
	}
}

func TestUnverifiedMajorIsDowngraded(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues: func(r int, seat string) []map[string]any {
			if seat == "alpha" {
				return []map[string]any{
					{"severity": "major", "text": "the API rate limit is 5 [UNVERIFIED]"},
					{"severity": "major", "text": "guess", "verified": false},
					{"severity": "major", "text": "grounded", "evidence": "line 3", "verified": true},
				}
			}
			return nil
		},
		standing: func(r int, seat string, listed []string) []string { return listed },
	}
	// chair tries to raise the unverified issue back to major: must stay minor
	s.override = func(kind, seat string, r int, call int) (string, bool, error) {
		if kind == "final" {
			return `{"final":"f","issues":[{"id":"I1","severity":"major","status":"open"}],"summary":"s"}`, true, nil
		}
		return "", false, nil
	}
	st := runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 1})
	if st.Issues[0].Severity != SevMinor || !st.Issues[0].Downgraded || !st.Issues[0].Unverified {
		t.Fatalf("I1 = %+v", st.Issues[0])
	}
	if st.Issues[1].Severity != SevMinor || st.Issues[2].Severity != SevMajor || st.Issues[2].Downgraded {
		t.Fatalf("I2/I3 = %+v / %+v", st.Issues[1], st.Issues[2])
	}
	if st.Rounds[0].Majors != 1 || st.Rounds[0].Minors != 2 {
		t.Fatalf("counts %d/%d", st.Rounds[0].Majors, st.Rounds[0].Minors)
	}
	if !strings.Contains(st.Final, "已降級") {
		t.Error("report should flag the downgrade")
	}
}

func TestDisputedAndMergedIssues(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues:  func(r int, seat string) []map[string]any { return []map[string]any{major("same problem " + seat)} },
		override: func(kind, seat string, r int, call int) (string, bool, error) {
			switch kind {
			case "draft":
				return `{"draft":"d","issues":[],"merges":[{"id":"I2","into":"I1"}]}`, true, nil
			case "vote":
				if seat == "alpha" {
					return `{"vote":"approve","standing_issues":["I1"],"resolved_issues":[]}`, true, nil
				}
				return `{"vote":"approve_with_amendments","standing_issues":[],"resolved_issues":["I1"],"amendments":[{"text":"change","against":"alpha"}]}`, true, nil
			}
			return "", false, nil
		},
	}
	st := runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 1})
	if st.Issues[1].MergedInto != "I1" || st.Issues[1].Status != IssueResolved {
		t.Fatalf("I2 should be merged into I1: %+v", st.Issues[1])
	}
	if st.Issues[0].Status != IssueDisputed {
		t.Fatalf("I1 should be disputed (alpha: stands, beta: resolved): %+v", st.Issues[0])
	}
	if st.Rounds[0].Majors != 1 {
		t.Fatalf("disputed majors still count, got %d", st.Rounds[0].Majors)
	}
	var amend bool
	for _, r := range st.Relations {
		if r.From == "beta" && r.To == "alpha" && r.Kind == "amendment" {
			amend = true
		}
	}
	if !amend {
		t.Fatalf("relation beta->alpha missing: %+v", st.Relations)
	}
}

func TestRelationsFromIssuesAndRejects(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues: func(r int, seat string) []map[string]any {
			if seat == "beta" {
				m := major("alpha is wrong")
				m["against"] = "alpha"
				return []map[string]any{m}
			}
			return nil
		},
		vote: func(r int, seat string) string {
			if seat == "alpha" {
				return "reject"
			}
			return "approve"
		},
	}
	st := runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 1})
	want := map[string]bool{"beta>alpha/issue": false, "alpha>chair/reject": false}
	for _, r := range st.Relations {
		want[r.From+">"+r.To+"/"+r.Kind] = true
	}
	for k, ok := range want {
		if !ok {
			t.Errorf("relation %s missing in %+v", k, st.Relations)
		}
	}
	if st.Rounds[0].Reject != 1 || st.Rounds[0].Approve != 1 {
		t.Fatalf("tally %d/%d/%d", st.Rounds[0].Approve, st.Rounds[0].Amend, st.Rounds[0].Reject)
	}
}

func TestParallelismIsBoundedAndRealistic(t *testing.T) {
	var seats []map[string]any
	for i := 0; i < 6; i++ {
		seats = append(seats, mkSeat(fmt.Sprintf("s%d", i), 1))
	}
	s := &scn{planner: seatsJSON(seats...), delay: 15 * time.Millisecond}
	runProblem(t, newTestEngine(s, Config{MaxParallel: 3}), Problem{MaxRounds: 1})
	if s.maxFly > 3 {
		t.Fatalf("max in flight %d exceeds limit 3", s.maxFly)
	}
	if s.maxFly < 2 {
		t.Fatalf("seats were not called in parallel (max in flight %d)", s.maxFly)
	}
}

func TestTokenBudgetStopsAndStillProducesReport(t *testing.T) {
	s := &scn{
		planner:  seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues:   func(r int, seat string) []map[string]any { return []map[string]any{major("x " + seat)} },
		standing: func(r int, seat string, listed []string) []string { return listed },
		tokens:   200,
	}
	// planner (300) + 2 openings (600) = 900 -> budget 1000 trips during the draft/votes
	st := runProblem(t, newTestEngine(s, Config{TokenBudget: 1000}), Problem{MaxRounds: 3})
	if st.Outcome != OutcomeBudget || st.Status != StatusDone {
		t.Fatalf("outcome %q status %q", st.Outcome, st.Status)
	}
	if !strings.Contains(st.Final, "預算用盡") {
		t.Fatalf("report should state the budget stop:\n%s", st.Final)
	}
	if st.Usage.Total() > 1000+4*300 {
		t.Fatalf("kept calling after the budget: %d tokens", st.Usage.Total())
	}
}

func TestCallTimeoutFailsTheCouncil(t *testing.T) {
	s := &scn{planner: seatsJSON(mkSeat("a", 1), mkSeat("b", 1)), delay: time.Minute}
	e := newTestEngine(s, Config{})
	e.callTimeout = 30 * time.Millisecond
	st, err := e.Run(context.Background(), Problem{Text: "p"})
	if err == nil || st.Status != StatusFailed || st.Outcome != OutcomeFailed {
		t.Fatalf("want failed council, got err=%v status=%q", err, st.Status)
	}
	if !strings.Contains(st.Error, "deadline") {
		t.Fatalf("error should mention the deadline: %q", st.Error)
	}
}

func TestRateLimitRetriesWithBackoff(t *testing.T) {
	s := &scn{planner: seatsJSON(mkSeat("a", 1), mkSeat("b", 1))}
	s.override = func(kind, seat string, r int, call int) (string, bool, error) {
		if kind == "opening" && seat == "a" && call == 1 {
			return "", true, fmt.Errorf("429 rate limit exceeded")
		}
		return "", false, nil
	}
	st := runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 1})
	if st.Rounds[0].Openings[0].Error != "" || s.counts["opening/a"] != 2 {
		t.Fatalf("rate-limited call should be retried once: %+v calls=%d", st.Rounds[0].Openings[0], s.counts["opening/a"])
	}
}

func TestStopCancelsRun(t *testing.T) {
	s := &scn{planner: seatsJSON(mkSeat("a", 1), mkSeat("b", 1)), delay: 50 * time.Millisecond}
	e := newTestEngine(s, Config{})
	ctx, cancel := context.WithCancel(context.Background())
	e.OnEvent = func(ev Event) {
		if ev.Kind == "seats" {
			cancel()
		}
	}
	st, _ := e.Run(ctx, Problem{Text: "p"})
	if st.Status != StatusStopped || st.Outcome != OutcomeStopped {
		t.Fatalf("status %q outcome %q", st.Status, st.Outcome)
	}
}

func TestRetireAndAddSeatBetweenRounds(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues: func(r int, seat string) []map[string]any {
			return []map[string]any{major(fmt.Sprintf("%s r%d", seat, r))}
		},
		standing: func(r int, seat string, listed []string) []string { return listed },
	}
	e := newTestEngine(s, Config{})
	e.OnEvent = func(ev Event) {
		if ev.Kind == "round.end" && ev.Round == 1 {
			if !e.RetireSeat("beta") {
				t.Error("retire failed")
			}
			if err := e.AddSeat(Seat{ID: "guest", Stance: "visitor", Boundaries: []string{"stay on topic"}}); err != nil {
				t.Error(err)
			}
		}
	}
	st := runProblem(t, e, Problem{MaxRounds: 2})
	if contains(st.Rounds[1].Speakers, "beta") || !contains(st.Rounds[1].Speakers, "guest") || !contains(st.Rounds[1].Speakers, "alpha") {
		t.Fatalf("round 2 speakers = %v", st.Rounds[1].Speakers)
	}
	for _, x := range st.Seats {
		if x.ID == "beta" && x.Status != SeatRetired {
			t.Fatalf("beta status %q", x.Status)
		}
	}
	if e.AddSeat(Seat{ID: "alpha", Stance: "dup", Boundaries: []string{"x"}}) == nil {
		t.Fatal("duplicate seat must be rejected")
	}
}

func TestPresetSeatsSkipPlanner(t *testing.T) {
	s := &scn{}
	st := runProblem(t, newTestEngine(s, Config{}), Problem{MaxRounds: 1, Seats: []Seat{
		{ID: "one", Stance: "a", Boundaries: []string{"b1"}}, {ID: "two", Stance: "b", Boundaries: []string{"b2"}}}})
	if len(s.requests("planner")) != 0 || len(st.Seats) != 2 || st.Seats[0].Origin != OriginUser {
		t.Fatalf("planner should be skipped: %+v", st.Seats)
	}
}

func TestStateIsPublishedAndSnapshotIsACopy(t *testing.T) {
	s := &scn{planner: seatsJSON(mkSeat("a", 1), mkSeat("b", 1))}
	e := newTestEngine(s, Config{})
	var n int32
	var last State
	var mu sync.Mutex
	e.OnState = func(st State) { atomic.AddInt32(&n, 1); mu.Lock(); last = st; mu.Unlock() }
	st := runProblem(t, e, Problem{MaxRounds: 1})
	if atomic.LoadInt32(&n) < 8 {
		t.Fatalf("expected a state push per phase, got %d", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if last.Status != StatusDone || len(last.Rounds) != 1 {
		t.Fatalf("last pushed state: %q rounds %d", last.Status, len(last.Rounds))
	}
	st.Seats[0].Name = "mutated"
	if e.Snapshot().Seats[0].Name == "mutated" {
		t.Fatal("Snapshot must be a deep copy")
	}
}

func TestExtractJSON(t *testing.T) {
	for in, want := range map[string]string{
		"{\"a\":1}":                          `{"a":1}`,
		"```json\n{\"a\":1}\n```":            `{"a":1}`,
		"Sure! Here: {\"a\":{\"b\":2}} done": `{"a":{"b":2}}`,
	} {
		got, err := extractJSON(in)
		if err != nil || got != want {
			t.Errorf("extractJSON(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := extractJSON("nothing"); err == nil {
		t.Error("expected error")
	}
}

func TestConfigDefaults(t *testing.T) {
	c := Config{}.withDefaults()
	if c.MaxRounds != 3 || c.DeadlockRounds != 2 || c.MaxParallel != 4 || c.Chair != "claude:opus" || len(c.SeatModels) < 3 || c.MinorThreshold != 2 {
		t.Fatalf("defaults: %+v", c)
	}
	agents := map[string]bool{}
	for _, m := range c.SeatModels {
		a, _, _ := strings.Cut(string(m), ":")
		agents[a] = true
	}
	if len(agents) < 3 {
		t.Fatalf("default seat models should mix agents: %v", c.SeatModels)
	}
}
