package council

import (
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

// Severity of an issue.
const (
	SevMajor = "major"
	SevMinor = "minor"
)

// Issue status.
const (
	IssueOpen     = "open"
	IssueResolved = "resolved"
	IssueDisputed = "disputed"
)

// Seat origins.
const (
	OriginInitial = "initial"
	OriginBreaker = "breaker"
	OriginUser    = "user"
)

// Seat statuses (computed for the views).
const (
	SeatActive  = "active"  // entered, speaks this round
	SeatStandby = "standby" // EntryRound is in the future
	SeatRetired = "retired"
)

// Council statuses.
const (
	StatusPlanning = "planning"
	StatusRunning  = "running"
	StatusDone     = "done"
	StatusFailed   = "failed"
	StatusStopped  = "stopped"
)

// Outcomes of a finished council.
const (
	OutcomeConverged  = "converged"
	OutcomeRoundLimit = "round_limit"
	OutcomeBudget     = "budget"
	OutcomeStopped    = "stopped"
	OutcomeFailed     = "failed"
)

// Votes.
const (
	VoteApprove = "approve"
	VoteAmend   = "amend"
	VoteReject  = "reject"
)

// Seat is one member of the council.
type Seat struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Stance     string         `json:"stance"`
	Focus      []string       `json:"focus,omitempty"`
	Boundaries []string       `json:"boundaries"` // boundary locks, injected into every prompt
	EntryRound int            `json:"entryRound"`
	Model      model.ModelRef `json:"model"`
	Origin     string         `json:"origin"`
	Reason     string         `json:"reason,omitempty"` // why this seat was chosen
	Tags       []string       `json:"tags,omitempty"`
	Retired    bool           `json:"retired,omitempty"`
	Status     string         `json:"status"` // active | standby | retired
}

// Issue is a defect found by a seat, tracked across rounds.
type Issue struct {
	ID            string `json:"id"`
	Seat          string `json:"seat"` // who raised it
	Severity      string `json:"severity"`
	Area          string `json:"area,omitempty"`
	Text          string `json:"text"`
	Evidence      string `json:"evidence,omitempty"`
	Status        string `json:"status"`
	Round         int    `json:"round"`                   // raised in
	ResolvedRound int    `json:"resolvedRound,omitempty"` // resolved in
	Against       string `json:"against,omitempty"`       // seat whose position it challenges ("chair" allowed)
	Unverified    bool   `json:"unverified,omitempty"`
	Downgraded    bool   `json:"downgraded,omitempty"`
	MergedInto    string `json:"mergedInto,omitempty"`
}

// Statement is one seat's opening statement in a round.
type Statement struct {
	Seat     string   `json:"seat"`
	Proposal string   `json:"proposal"`
	Issues   []string `json:"issues,omitempty"` // ids registered from this statement
	Error    string   `json:"error,omitempty"`
}

// Amendment is a change a voter wants in the draft.
type Amendment struct {
	Text    string `json:"text"`
	Against string `json:"against,omitempty"`
}

// Vote is one seat's vote on the chair draft.
type Vote struct {
	Seat       string      `json:"seat"`
	Vote       string      `json:"vote"`
	Reason     string      `json:"reason,omitempty"`
	Amendments []Amendment `json:"amendments,omitempty"`
	Standing   []string    `json:"standing,omitempty"` // issue ids the seat says still hold
	Resolved   []string    `json:"resolved,omitempty"`
	Error      string      `json:"error,omitempty"`
}

// Usage is token/call accounting.
type Usage struct {
	InputTokens  int   `json:"inputTokens"`
	OutputTokens int   `json:"outputTokens"`
	Calls        int   `json:"calls"`
	Millis       int64 `json:"millis"`
}

// Total tokens.
func (u Usage) Total() int { return u.InputTokens + u.OutputTokens }

func (u *Usage) add(o Usage) {
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
	u.Calls += o.Calls
	u.Millis += o.Millis
}

// Round is one adversarial round: opening -> chair draft -> votes -> final.
type Round struct {
	N          int         `json:"n"`
	Focus      string      `json:"focus"`
	Phase      string      `json:"phase"` // opening | draft | vote | final | done
	Speakers   []string    `json:"speakers"`
	Openings   []Statement `json:"openings"`
	Draft      string      `json:"draft"`
	Votes      []Vote      `json:"votes"`
	Final      string      `json:"final"`
	Summary    string      `json:"summary,omitempty"`
	Majors     int         `json:"majors"`
	Minors     int         `json:"minors"`
	Approve    int         `json:"approve"`
	Amend      int         `json:"amend"`
	Reject     int         `json:"reject"`
	Deadlocked bool        `json:"deadlocked"`
	Breaker    string      `json:"breaker,omitempty"` // seat id added because of the deadlock
	Usage      Usage       `json:"usage"`
}

// Relation is an edge of the "who challenged whom" graph.
type Relation struct {
	From  string `json:"from"`
	To    string `json:"to"`   // seat id or "chair"
	Kind  string `json:"kind"` // issue | amendment | reject
	Count int    `json:"count"`
}

// State is everything about one council; it is what state.json holds and what
// the pages render.
type State struct {
	ID        string           `json:"id"`
	Title     string           `json:"title"`
	Problem   string           `json:"problem"`
	Context   string           `json:"context,omitempty"`
	Files     []string         `json:"files,omitempty"`
	Project   model.ID         `json:"project,omitempty"`
	Folders   []string         `json:"folders,omitempty"`
	Caller    model.ID         `json:"caller,omitempty"`
	Chair     model.ModelRef   `json:"chair"`
	Status    string           `json:"status"`
	Outcome   string           `json:"outcome,omitempty"`
	Phase     string           `json:"phase"`
	Round     int              `json:"round"`
	MaxRounds int              `json:"maxRounds"`
	Agenda    []string         `json:"agenda,omitempty"`
	Seats     []Seat           `json:"seats"`
	Issues    []Issue          `json:"issues"`
	Rounds    []Round          `json:"rounds"`
	Relations []Relation       `json:"relations"`
	Final     string           `json:"final,omitempty"`
	Error     string           `json:"error,omitempty"`
	Artifact  model.ID         `json:"artifact,omitempty"`
	Usage     Usage            `json:"usage"`
	SeatUsage map[string]Usage `json:"seatUsage"`
	Budget    int              `json:"budget"`
	Breakers  int              `json:"breakers"`
	LastBreak int              `json:"lastBreakerEntry"` // entry round of the latest breaker
	Created   time.Time        `json:"created"`
	Updated   time.Time        `json:"updated"`
}

// Event is appended to transcript.jsonl and pushed to the views.
type Event struct {
	Time  time.Time `json:"time"`
	Kind  string    `json:"kind"` // plan | seats | round.start | phase | statement | draft | vote | round.end | breaker | seat.retired | done | error
	Round int       `json:"round,omitempty"`
	Seat  string    `json:"seat,omitempty"`
	Phase string    `json:"phase,omitempty"`
	Text  string    `json:"text,omitempty"`
	Data  any       `json:"data,omitempty"`
}

// Problem is the input of a council.
type Problem struct {
	Title     string
	Text      string
	Context   string
	Grounding string // contents of grounding files; seats may cite only these
	Files     []string
	Folders   []string
	Models    []model.ModelRef // seat models; empty = Config.SeatModels
	MaxRounds int
	Focus     []string // per-round focus overrides (last one repeats)
	Seats     []Seat   // preset seats; skips the planner when non-empty
}
