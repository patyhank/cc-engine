package skills

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

const maxTranscriptBytes = 60 << 10

const distillSystem = `You extract reusable agent skills from finished work.
Only extract a skill when the procedure is (1) non-obvious, (2) repeatable, and (3) was verified to work in the material.
Most material should yield NOTHING; returning {"skills":[]} is the expected common answer.
A skill is a SKILL.md body: when to use it, then concrete steps. No credentials, no personal absolute paths, no destructive commands.
Name: lowercase-kebab-case. Description: one sentence saying WHEN to use the skill.
Reply with JSON only:
{"skills":[{"name":string,"description":string,"body":string,"evidence":[string]}]}
evidence: short quotes or facts from the material showing the procedure worked.`

func (e *Ext) learnerModel() model.ModelRef { return model.ModelRef(e.settings().Learner) }

func extractJSON(s string) string {
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return s
	}
	return s[i : j+1]
}

// material gathers what the learner reads for one queue entry.
func (e *Ext) material(q QueueEntry) string {
	var sb strings.Builder
	if q.Title != "" || q.Goal != "" || q.Result != "" {
		fmt.Fprintf(&sb, "Task: %s\nGoal: %s\nResult: %s\n\n", q.Title, q.Goal, q.Result)
	}
	if q.Transcript != "" {
		if f, err := os.Open(q.Transcript); err == nil {
			if st, err := f.Stat(); err == nil {
				off := st.Size() - maxTranscriptBytes
				if off < 0 {
					off = 0
				}
				buf := make([]byte, st.Size()-off)
				n, _ := f.ReadAt(buf, off)
				sb.WriteString("Transcript (tail):\n" + string(buf[:n]))
			}
			f.Close()
		}
	}
	if sb.Len() == 0 && q.Session != "" {
		for _, it := range e.host.Sessions().Output(q.Session, 80) {
			if it.Text != "" {
				sb.WriteString(string(it.Kind) + ": " + it.Text + "\n")
			}
		}
	}
	return sb.String()
}

// Distill reads the collection queue, asks the learner model for skill
// candidates and submits them under the promotion policy. It returns the number
// of candidates created (including auto-promoted ones).
func (e *Ext) Distill(ctx context.Context) (int, error) {
	e.busy.Lock()
	defer e.busy.Unlock()
	set := e.settings()
	queue := e.lib.Queue()
	if len(queue) > set.MaxPerRun {
		queue = queue[:set.MaxPerRun]
	}
	if len(queue) == 0 {
		return 0, nil
	}
	existing := []string{}
	for _, m := range e.lib.Skills() {
		existing = append(existing, "- "+m.Name+": "+m.Description)
	}
	created := 0
	var done, retry []string
	var firstErr error
	for _, q := range queue {
		mat := e.material(q)
		if strings.TrimSpace(mat) == "" {
			done = append(done, q.ID)
			continue
		}
		resp, err := e.host.Agents().Complete(ctx, extapi.CompleteRequest{
			Model: e.learnerModel(), System: distillSystem, ReadOnly: true, JSON: true,
			Prompt: "Existing skills (do not duplicate):\n" + strings.Join(existing, "\n") + "\n\nMaterial:\n" + mat,
		})
		if err != nil {
			retry = append(retry, q.ID)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		var out struct {
			Skills []struct {
				Name        string   `json:"name"`
				Description string   `json:"description"`
				Body        string   `json:"body"`
				Evidence    []string `json:"evidence"`
			} `json:"skills"`
		}
		if json.Unmarshal([]byte(extractJSON(resp.Text)), &out) != nil {
			retry = append(retry, q.ID)
			continue
		}
		done = append(done, q.ID)
		for _, s := range out.Skills {
			c := Candidate{Kind: KindNew, Name: s.Name, Description: s.Description, Body: s.Body}
			ev := s.Evidence
			if len(ev) == 0 {
				ev = []string{"(learner gave no quote)"}
			}
			for _, snip := range ev {
				c.Evidence = append(c.Evidence, Evidence{Session: q.Session, Source: q.ID, Snippet: clip(snip, 400), Time: e.now()})
			}
			if _, _, err := e.submit(c); err != nil {
				e.host.Log().Info("skills: candidate dropped", "name", s.Name, "err", err.Error())
				continue
			}
			created++
		}
	}
	e.lib.Settle(done, retry, 3)
	return created, firstErr
}

// ---------------------------------------------------------------- stats

// Stats summarizes a skill's usage. Score = helpful / uses with exponential
// time decay (30-day half-life); uses nobody rated count 0.5, unhelpful
// feedback and user corrections count 0.
type Stats struct {
	Name        string    `json:"name"`
	Uses        int       `json:"uses"`
	Helpful     int       `json:"helpful"`
	Unhelpful   int       `json:"unhelpful"`
	Corrections int       `json:"corrections"`
	Score       float64   `json:"score"`
	LastUsed    time.Time `json:"lastUsed,omitempty"`
}

const decayHalfLife = 30 * 24 * time.Hour

// ComputeStats folds usage events into per-skill stats at time now.
func ComputeStats(events []UsageEvent, now time.Time) map[string]*Stats {
	type acc struct{ use, help, neg float64 }
	accs := map[string]*acc{}
	out := map[string]*Stats{}
	for _, ev := range events {
		s, a := out[ev.Skill], accs[ev.Skill]
		if s == nil {
			s, a = &Stats{Name: ev.Skill}, &acc{}
			out[ev.Skill], accs[ev.Skill] = s, a
		}
		w := math.Pow(0.5, float64(now.Sub(ev.Time))/float64(decayHalfLife))
		if w > 1 || math.IsNaN(w) {
			w = 1
		}
		switch ev.Type {
		case UseInvoke:
			s.Uses++
			a.use += w
		case UseHelpful:
			s.Helpful++
			a.help += w
		case UseUnhelpful:
			s.Unhelpful++
			a.neg += w
		case UseCorrect:
			s.Corrections++
			a.neg += w
		}
		if ev.Time.After(s.LastUsed) {
			s.LastUsed = ev.Time
		}
	}
	for n, s := range out {
		a := accs[n]
		den := math.Max(a.use, a.help+a.neg)
		if den == 0 {
			s.Score = 1
			continue
		}
		s.Score = (a.help + 0.5*math.Max(0, a.use-a.help-a.neg)) / den
	}
	return out
}

// Stats returns stats for every skill with usage, plus zero entries for live
// skills never used.
func (e *Ext) Stats() map[string]*Stats {
	st := ComputeStats(e.lib.Usage(), e.now())
	for _, m := range e.lib.Skills() {
		if st[m.Name] == nil {
			st[m.Name] = &Stats{Name: m.Name, Score: 1}
		}
	}
	return st
}

// ---------------------------------------------------------------- reflect / archive

const reflectSystem = `You maintain an agent skill from its usage record.
Compare the successful and failed uses (notes, user corrections). Propose a revision only if the record shows a concrete flaw or gap; otherwise answer revise=false.
Keep the skill's purpose; keep it concise; no credentials, personal absolute paths or destructive commands.
Reply with JSON only: {"revise":boolean,"description":string,"body":string,"reason":string}`

// Reflect proposes revisions for live skills that have new usage since their
// last reflection. Revisions go through the revision promotion policy.
func (e *Ext) Reflect(ctx context.Context) (int, error) {
	e.busy.Lock()
	defer e.busy.Unlock()
	events := e.lib.Usage()
	pending := map[string]bool{}
	for _, c := range e.lib.Candidates(StatusPending) {
		if c.Kind == KindRevision {
			pending[c.Name] = true
		}
	}
	made := 0
	var firstErr error
	for _, m := range e.lib.Skills() {
		if pending[m.Name] {
			continue
		}
		var recent []UsageEvent
		for _, ev := range events {
			if ev.Skill == m.Name && ev.Time.After(m.ReflectedAt) {
				recent = append(recent, ev)
			}
		}
		if len(recent) == 0 {
			continue
		}
		content, err := e.lib.Content(m.Name)
		if err != nil {
			continue
		}
		var sb strings.Builder
		for _, ev := range recent {
			fmt.Fprintf(&sb, "- %s %s %s\n", ev.Time.Format("2006-01-02"), ev.Type, ev.Note)
		}
		resp, err := e.host.Agents().Complete(ctx, extapi.CompleteRequest{
			Model: e.learnerModel(), System: reflectSystem, ReadOnly: true, JSON: true,
			Prompt: "Current SKILL.md:\n" + content + "\nUsage record since last reflection:\n" + sb.String(),
		})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		e.lib.SetReflected(m.Name, e.now())
		var out struct {
			Revise      bool   `json:"revise"`
			Description string `json:"description"`
			Body        string `json:"body"`
			Reason      string `json:"reason"`
		}
		if json.Unmarshal([]byte(extractJSON(resp.Text)), &out) != nil || !out.Revise || strings.TrimSpace(out.Body) == "" {
			continue
		}
		desc := out.Description
		if strings.TrimSpace(desc) == "" {
			desc = m.Description
		}
		ev := make([]Evidence, 0, len(recent))
		for _, u := range recent {
			ev = append(ev, Evidence{Session: u.Session, Source: u.Type, Snippet: strings.TrimSpace(u.Type + " " + u.Note), Time: u.Time})
		}
		if _, _, err := e.submit(Candidate{Kind: KindRevision, Name: m.Name, Description: desc, Body: out.Body, Reason: out.Reason, Evidence: ev}); err != nil {
			e.host.Log().Info("skills: revision dropped", "name", m.Name, "err", err.Error())
			continue
		}
		made++
	}
	return made, firstErr
}

// minRatedForScore is how many usage events a skill needs before a low score
// can archive it.
const minRatedForScore = 3

// ArchiveStale archives skills unused for ArchiveAfterDays or with a low score.
func (e *Ext) ArchiveStale() ([]string, error) {
	set := e.settings()
	now := e.now()
	stats := e.Stats()
	var archived []string
	for _, m := range e.lib.Skills() {
		s := stats[m.Name]
		last := m.Updated
		if m.Created.After(last) {
			last = m.Created
		}
		if s != nil && s.LastUsed.After(last) {
			last = s.LastUsed
		}
		reason := ""
		if now.Sub(last) > time.Duration(set.ArchiveAfterDays)*24*time.Hour {
			reason = fmt.Sprintf("%d 天沒有使用", set.ArchiveAfterDays)
		} else if s != nil && s.Uses+s.Helpful+s.Unhelpful+s.Corrections >= minRatedForScore && s.Score < set.MinScore {
			reason = fmt.Sprintf("分數偏低 (%.2f)", s.Score)
		}
		if reason == "" {
			continue
		}
		if err := e.lib.Archive(m.Name, reason); err != nil {
			return archived, err
		}
		archived = append(archived, m.Name)
	}
	if len(archived) > 0 {
		e.published()
	}
	return archived, nil
}

// Overlap is a pair of live skills with similar content (merge suggestion).
type Overlap struct {
	A, B    string
	Jaccard float64
}

// Overlaps suggests merges: pairs whose description+body token sets have
// Jaccard similarity >= threshold.
func (e *Ext) Overlaps(threshold float64) []Overlap {
	metas := e.lib.Skills()
	sets := make([]map[string]bool, len(metas))
	for i, m := range metas {
		c, _ := e.lib.Content(m.Name)
		set := map[string]bool{}
		for _, w := range strings.FieldsFunc(strings.ToLower(c), func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 0x2e80)
		}) {
			if len(w) > 2 {
				set[w] = true
			}
		}
		sets[i] = set
	}
	var out []Overlap
	for i := range metas {
		for j := i + 1; j < len(metas); j++ {
			inter := 0
			for w := range sets[i] {
				if sets[j][w] {
					inter++
				}
			}
			union := len(sets[i]) + len(sets[j]) - inter
			if union > 0 && float64(inter)/float64(union) >= threshold {
				out = append(out, Overlap{metas[i].Name, metas[j].Name, float64(inter) / float64(union)})
			}
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Jaccard > out[b].Jaccard })
	return out
}
