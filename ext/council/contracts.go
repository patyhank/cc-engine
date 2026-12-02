package council

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/patyhank/cc-engine/pkg/model"
)

// JSON contracts. Every model reply is parsed strictly: extractJSON finds the
// JSON object, the typed parse function validates it, and callJSON retries once
// with a repair prompt that quotes the validation error.

const (
	schemaPlanner = `{"title":"short title","seats":[{"id":"kebab-case","name":"display name","stance":"what this seat cares about","focus":["review lens"],"boundaries":["hard limit the seat must never violate"],"entry_round":1,"entry_locked":false,"tags":["art|copy|brand|..."],"model":"agent:model","reason":"why this seat was chosen"}],"agenda":["focus of round 1","focus of round 2"]}`
	schemaOpening = `{"proposal":"your position and proposal","issues":[{"severity":"major|minor","area":"short area","text":"the defect","evidence":"quote from the given material, or empty","verified":true,"against":"seat id | chair | empty"}]}`
	schemaDraft   = `{"draft":"markdown draft vN","issues":[{"id":"existing issue id","severity":"major|minor","status":"open|resolved|disputed","text":"optional rewrite"}],"merges":[{"id":"duplicate issue id","into":"surviving issue id"}],"notes":"optional"}`
	schemaVote    = `{"vote":"approve|approve_with_amendments|reject","reason":"why","amendments":[{"text":"change wanted","against":"seat id | chair | empty"}],"standing_issues":["ids that still hold"],"resolved_issues":["ids you consider resolved"],"new_issues":[{"severity":"major|minor","area":"","text":"","evidence":"","verified":true,"against":""}]}`
	schemaFinal   = `{"final":"markdown final text","issues":[{"id":"issue id","severity":"major|minor","status":"open|resolved|disputed"}],"summary":"one paragraph on what changed this round"}`
	schemaBreaker = `{"seat":{"id":"kebab-case","name":"","stance":"","focus":[""],"boundaries":["..."],"model":"agent:model","reason":"why an outside view helps break the deadlock"}}`
)

var fenceRe = regexp.MustCompile("(?s)^```[a-zA-Z]*\\s*(.*?)```\\s*$")

// extractJSON returns the outermost JSON object in a model reply.
func extractJSON(s string) (string, error) {
	s = strings.TrimSpace(s)
	if m := fenceRe.FindStringSubmatch(s); m != nil {
		s = strings.TrimSpace(m[1])
	}
	i := strings.Index(s, "{")
	j := strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return "", fmt.Errorf("reply contains no JSON object")
	}
	return s[i : j+1], nil
}

func decodeStrict(s string, v any) error {
	raw, err := extractJSON(s)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	dash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func validSeverity(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case SevMajor:
		return SevMajor, true
	case SevMinor:
		return SevMinor, true
	}
	return "", false
}

func validStatus(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case IssueOpen:
		return IssueOpen, true
	case IssueResolved:
		return IssueResolved, true
	case IssueDisputed:
		return IssueDisputed, true
	}
	return "", false
}

// validModelRef reports whether s looks like "agent:model" with a known agent.
func validModelRef(s string) bool {
	a, _, ok := strings.Cut(s, ":")
	if !ok {
		return false
	}
	for _, id := range model.AllAgents {
		if string(id) == a {
			return true
		}
	}
	return false
}

// ---- planner

type plannerSeat struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Stance      string   `json:"stance"`
	Focus       []string `json:"focus"`
	Boundaries  []string `json:"boundaries"`
	EntryRound  int      `json:"entry_round"`
	EntryLocked bool     `json:"entry_locked"`
	Tags        []string `json:"tags"`
	Model       string   `json:"model"`
	Reason      string   `json:"reason"`
}

type plannerReply struct {
	Title  string        `json:"title"`
	Seats  []plannerSeat `json:"seats"`
	Agenda []string      `json:"agenda"`
}

func (e *Engine) parsePlanner(s string) (plannerReply, error) {
	var r plannerReply
	if err := decodeStrict(s, &r); err != nil {
		return r, err
	}
	if len(r.Seats) < 2 {
		return r, fmt.Errorf("seats: need at least 2 seats, got %d", len(r.Seats))
	}
	if len(r.Seats) > e.cfg.MaxSeats {
		return r, fmt.Errorf("seats: at most %d seats, got %d", e.cfg.MaxSeats, len(r.Seats))
	}
	seen := map[string]bool{}
	for i := range r.Seats {
		x := &r.Seats[i]
		x.ID = slug(x.ID)
		if x.ID == "" || x.ID == "chair" {
			return r, fmt.Errorf("seats[%d].id: must be a non-empty kebab-case id other than 'chair'", i)
		}
		if seen[x.ID] {
			return r, fmt.Errorf("seats[%d].id: duplicate id %q", i, x.ID)
		}
		seen[x.ID] = true
		if strings.TrimSpace(x.Stance) == "" {
			return r, fmt.Errorf("seats[%d].stance: required", i)
		}
		if len(x.Boundaries) == 0 {
			return r, fmt.Errorf("seats[%d].boundaries: at least one boundary lock is required", i)
		}
		if x.EntryRound < 0 {
			return r, fmt.Errorf("seats[%d].entry_round: must be >= 1", i)
		}
		if strings.TrimSpace(x.Name) == "" {
			x.Name = x.ID
		}
	}
	return r, nil
}

// ---- opening

type rawIssue struct {
	Severity string `json:"severity"`
	Area     string `json:"area"`
	Text     string `json:"text"`
	Evidence string `json:"evidence"`
	Verified *bool  `json:"verified"`
	Against  string `json:"against"`
}

type openingReply struct {
	Proposal string     `json:"proposal"`
	Issues   []rawIssue `json:"issues"`
}

func checkRawIssues(path string, in []rawIssue) error {
	for i := range in {
		sev, ok := validSeverity(in[i].Severity)
		if !ok {
			return fmt.Errorf("%s[%d].severity: must be \"major\" or \"minor\", got %q", path, i, in[i].Severity)
		}
		in[i].Severity = sev
		if strings.TrimSpace(in[i].Text) == "" {
			return fmt.Errorf("%s[%d].text: required", path, i)
		}
	}
	return nil
}

func parseOpening(s string) (openingReply, error) {
	var r openingReply
	if err := decodeStrict(s, &r); err != nil {
		return r, err
	}
	if strings.TrimSpace(r.Proposal) == "" {
		return r, fmt.Errorf("proposal: required")
	}
	return r, checkRawIssues("issues", r.Issues)
}

// ---- chair draft

type issueUpdate struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Status   string `json:"status"`
	Text     string `json:"text"`
}

type mergeReq struct {
	ID   string `json:"id"`
	Into string `json:"into"`
}

type draftReply struct {
	Draft  string        `json:"draft"`
	Issues []issueUpdate `json:"issues"`
	Merges []mergeReq    `json:"merges"`
	Notes  string        `json:"notes"`
}

// parseDraft validates against the known issue ids.
func parseDraft(known map[string]bool) func(string) (draftReply, error) {
	return func(s string) (draftReply, error) {
		var r draftReply
		if err := decodeStrict(s, &r); err != nil {
			return r, err
		}
		if strings.TrimSpace(r.Draft) == "" {
			return r, fmt.Errorf("draft: required")
		}
		if err := checkUpdates(known, r.Issues, false); err != nil {
			return r, err
		}
		for i, m := range r.Merges {
			if !known[m.ID] || !known[m.Into] || m.ID == m.Into {
				return r, fmt.Errorf("merges[%d]: unknown or identical ids %q -> %q", i, m.ID, m.Into)
			}
		}
		return r, nil
	}
}

func checkUpdates(known map[string]bool, ups []issueUpdate, statusRequired bool) error {
	for i := range ups {
		u := &ups[i]
		if !known[u.ID] {
			return fmt.Errorf("issues[%d].id: unknown issue id %q", i, u.ID)
		}
		if u.Severity != "" {
			sev, ok := validSeverity(u.Severity)
			if !ok {
				return fmt.Errorf("issues[%d].severity: must be major|minor, got %q", i, u.Severity)
			}
			u.Severity = sev
		}
		if u.Status != "" {
			st, ok := validStatus(u.Status)
			if !ok {
				return fmt.Errorf("issues[%d].status: must be open|resolved|disputed, got %q", i, u.Status)
			}
			u.Status = st
		} else if statusRequired {
			return fmt.Errorf("issues[%d].status: required", i)
		}
	}
	return nil
}

// ---- vote

type voteReply struct {
	Vote       string      `json:"vote"`
	Reason     string      `json:"reason"`
	Amendments []Amendment `json:"amendments"`
	Standing   []string    `json:"standing_issues"`
	Resolved   []string    `json:"resolved_issues"`
	NewIssues  []rawIssue  `json:"new_issues"`
}

func normalizeVote(v string) (string, bool) {
	v = strings.ToLower(strings.NewReplacer("-", "_", " ", "_").Replace(strings.TrimSpace(v)))
	switch v {
	case "approve":
		return VoteApprove, true
	case "approve_with_amendments", "amend", "amendments":
		return VoteAmend, true
	case "reject":
		return VoteReject, true
	}
	return "", false
}

func parseVote(known map[string]bool) func(string) (voteReply, error) {
	return func(s string) (voteReply, error) {
		var r voteReply
		if err := decodeStrict(s, &r); err != nil {
			return r, err
		}
		v, ok := normalizeVote(r.Vote)
		if !ok {
			return r, fmt.Errorf("vote: must be approve|approve_with_amendments|reject, got %q", r.Vote)
		}
		r.Vote = v
		for _, list := range [][]string{r.Standing, r.Resolved} {
			for _, id := range list {
				if !known[id] {
					return r, fmt.Errorf("unknown issue id %q in standing_issues/resolved_issues", id)
				}
			}
		}
		return r, checkRawIssues("new_issues", r.NewIssues)
	}
}

// ---- chair final

type finalReply struct {
	Final   string        `json:"final"`
	Issues  []issueUpdate `json:"issues"`
	Summary string        `json:"summary"`
}

func parseFinal(known map[string]bool) func(string) (finalReply, error) {
	return func(s string) (finalReply, error) {
		var r finalReply
		if err := decodeStrict(s, &r); err != nil {
			return r, err
		}
		if strings.TrimSpace(r.Final) == "" {
			return r, fmt.Errorf("final: required")
		}
		return r, checkUpdates(known, r.Issues, true)
	}
}

// ---- breaker

type breakerReply struct {
	Seat plannerSeat `json:"seat"`
}

func parseBreaker(s string) (breakerReply, error) {
	var r breakerReply
	if err := decodeStrict(s, &r); err != nil {
		return r, err
	}
	r.Seat.ID = slug(r.Seat.ID)
	if r.Seat.ID == "" || strings.TrimSpace(r.Seat.Stance) == "" || len(r.Seat.Boundaries) == 0 {
		return r, fmt.Errorf("seat: id, stance and boundaries are required")
	}
	if strings.TrimSpace(r.Seat.Name) == "" {
		r.Seat.Name = r.Seat.ID
	}
	return r, nil
}
