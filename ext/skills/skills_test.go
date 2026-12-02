package skills

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

type fakeHost struct {
	extapi.Host
	dir      string
	mu       sync.Mutex
	settings string
	events   []model.Event
	notes    []model.Notification
	status   map[string]string
	sess     map[model.ID]model.Session
	complete func(extapi.CompleteRequest) (extapi.CompleteResponse, error)
	reqs     []extapi.CompleteRequest
	evCh     chan model.Event
	out      map[model.ID][]model.OutputItem
}

func (f *fakeHost) Storage() string { return f.dir }
func (f *fakeHost) Settings(v any) error {
	if f.settings == "" {
		return nil
	}
	return json.Unmarshal([]byte(f.settings), v)
}
func (f *fakeHost) Log() *slog.Logger            { return slog.Default() }
func (f *fakeHost) UI() extapi.UIAPI             { return (*fakeUI)(f) }
func (f *fakeHost) Events() extapi.EventsAPI     { return (*fakeEv)(f) }
func (f *fakeHost) Sessions() extapi.SessionsAPI { return (*fakeSess)(f) }
func (f *fakeHost) Agents() extapi.AgentsAPI     { return (*fakeAgents)(f) }

type fakeUI fakeHost

func (u *fakeUI) Notify(n model.Notification) {
	u.mu.Lock()
	u.notes = append(u.notes, n)
	u.mu.Unlock()
}
func (u *fakeUI) SetStatus(id, t string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.status == nil {
		u.status = map[string]string{}
	}
	u.status[id] = t
}
func (u *fakeUI) Decorate(model.ID, model.OutputItem) {}
func (u *fakeUI) Post(string, any) error              { return nil }
func (u *fakeUI) Confirm(context.Context, string, string) (bool, error) {
	return true, nil
}

type fakeEv fakeHost

func (f *fakeEv) Subscribe(...model.EventKind) (<-chan model.Event, func()) {
	return f.evCh, func() {}
}
func (f *fakeEv) Publish(ev model.Event) { f.mu.Lock(); f.events = append(f.events, ev); f.mu.Unlock() }

type fakeSess fakeHost

func (s *fakeSess) List() []model.Session { return nil }
func (s *fakeSess) Get(id model.ID) (model.Session, bool) {
	v, ok := s.sess[id]
	return v, ok
}
func (s *fakeSess) Send(model.ID, string, bool) error            { return nil }
func (s *fakeSess) Output(id model.ID, _ int) []model.OutputItem { return s.out[id] }

type fakeAgents fakeHost

func (a *fakeAgents) List(context.Context) ([]extapi.AgentInfo, error) { return nil, nil }
func (a *fakeAgents) Complete(_ context.Context, r extapi.CompleteRequest) (extapi.CompleteResponse, error) {
	a.mu.Lock()
	a.reqs = append(a.reqs, r)
	a.mu.Unlock()
	return a.complete(r)
}

func newExt(t *testing.T, settings string) (*Ext, *fakeHost) {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	h := &fakeHost{dir: t.TempDir(), settings: settings, evCh: make(chan model.Event, 8), sess: map[model.ID]model.Session{}}
	e := New()
	if err := e.Activate(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Deactivate() })
	return e, h
}

const goodBody = "## When\nA Go package needs the race detector.\n\n1. Run go test -race ./...\n2. Fix every reported race before continuing.\n"

func newCand(name string, sessions ...model.ID) Candidate {
	c := Candidate{Kind: KindNew, Name: name, Description: "Run the race detector on Go packages", Body: goodBody}
	for _, s := range sessions {
		c.Evidence = append(c.Evidence, Evidence{Session: s, Snippet: "worked"})
	}
	return c
}

func TestContentRoundTrip(t *testing.T) {
	c := Content("go-race", "Use when: a Go test is flaky & racy", "body text")
	name, desc, body, err := ParseContent(c)
	if err != nil || name != "go-race" || desc != "Use when: a Go test is flaky & racy" || body != "body text" {
		t.Fatalf("%q %q %q %v\n%s", name, desc, body, err, c)
	}
	if !strings.HasPrefix(c, "---\nname: go-race\ndescription: ") {
		t.Fatalf("frontmatter: %s", c)
	}
	if _, _, _, err := ParseContent("no frontmatter"); err == nil {
		t.Fatal("expected error")
	}
}

func TestScan(t *testing.T) {
	bad := map[string]string{
		"credential":   "export API_KEY=abcd1234efgh5678",
		"private-path": "open C:\\Users\\bob\\secrets.txt",
		"destructive":  "then run rm -rf build and git push --force",
	}
	for kind, text := range bad {
		got := Scan(text)
		if len(got) == 0 || got[0] != kind {
			t.Errorf("%s: %v", kind, got)
		}
	}
	for _, text := range []string{"/home/alice/work", "sk-abcdefghijklmnopqrstuvwxyz", "DROP TABLE users", "-----BEGIN RSA PRIVATE KEY-----"} {
		if len(Scan(text)) == 0 {
			t.Errorf("not flagged: %s", text)
		}
	}
	if got := Scan(goodBody + "Use ~/project and go test ./..."); len(got) != 0 {
		t.Errorf("false positive: %v", got)
	}
}

func TestLineDiff(t *testing.T) {
	d := LineDiff("a\nb\nc\n", "a\nB\nc\n")
	if d != " a\n-b\n+B\n c\n" {
		t.Fatalf("diff: %q", d)
	}
	if hasChange(LineDiff("x", "x")) {
		t.Fatal("no change expected")
	}
}

func TestPromotionPolicy(t *testing.T) {
	two := newCand("a", "s1", "s2")
	one := newCand("a", "s1")
	rev := Candidate{Kind: KindRevision, Name: "a", Description: "d", Body: goodBody}
	dirty := two
	dirty.Body = "run rm -rf /tmp/x"
	cases := []struct {
		name string
		s    Settings
		c    Candidate
		want bool
	}{
		{"review never bypasses", Settings{Promotion: "review", MinEvidence: 1}, two, false},
		{"bypass with enough evidence", Settings{Promotion: "always_bypass", MinEvidence: 2}, two, true},
		{"bypass alias from toml", Settings{Promotion: "bypass", MinEvidence: 2}, two, true},
		{"bypass but too little evidence", Settings{Promotion: "always_bypass", MinEvidence: 2}, one, false},
		{"same session twice is one evidence", Settings{Promotion: "always_bypass", MinEvidence: 2}, newCand("a", "s1", "s1"), false},
		{"scan blocks bypass", Settings{Promotion: "always_bypass", MinEvidence: 1}, dirty, false},
		{"revision inherits bypass", Settings{Promotion: "always_bypass"}, rev, true},
		{"revision separate: review", Settings{Promotion: "always_bypass", RevisionPromotion: "review"}, rev, false},
		{"revision separate: bypass, new needs review", Settings{Promotion: "review", RevisionPromotion: "always_bypass"}, rev, true},
		{"new stays review when only revisions bypass", Settings{Promotion: "review", RevisionPromotion: "always_bypass", MinEvidence: 1}, two, false},
	}
	for _, c := range cases {
		if got := ShouldBypass(c.s, c.c); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestPluginDirLayout(t *testing.T) {
	e, h := newExt(t, "")
	if args := e.PluginArgs(); args != nil {
		t.Fatalf("empty library must not add --plugin-dir: %v", args)
	}
	c, err := e.lib.AddCandidate(newCand("go-race", "s1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.Adopt(c.ID, nil, "user"); err != nil {
		t.Fatal(err)
	}
	dir, n, err := e.PluginDir()
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if dir != filepath.Join(h.dir, "plugin") {
		t.Fatalf("dir %s not under storage", dir)
	}
	var pj struct{ Name, Version string }
	b, err := os.ReadFile(filepath.Join(dir, ".claude-plugin", "plugin.json"))
	if err != nil || json.Unmarshal(b, &pj) != nil || pj.Name != "cce-skills" {
		t.Fatalf("plugin.json: %s %v", b, err)
	}
	md, err := os.ReadFile(filepath.Join(dir, "skills", "go-race", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	name, desc, body, err := ParseContent(string(md))
	if err != nil || name != "go-race" || desc == "" || !strings.Contains(body, "go test -race") {
		t.Fatalf("SKILL.md: %s", md)
	}
	args := e.PluginArgs()
	if len(args) != 2 || args[0] != "--plugin-dir" || args[1] != dir {
		t.Fatalf("args: %v", args)
	}
	// plugin_dir tool
	var out any
	for _, tl := range e.Manifest().Contributes.MCPTools {
		if tl.Name == "plugin_dir" {
			out, _ = tl.Handle(context.Background(), h, "s", nil)
		}
	}
	if out.(map[string]any)["dir"] != dir {
		t.Fatalf("tool: %v", out)
	}
	// event published for the app
	found := false
	for _, ev := range h.events {
		if ev.Kind == model.EvExtension && strings.Contains(string(ev.Data), "plugin_dir") {
			found = true
		}
	}
	if !found || h.status["skills"] != "1 skills" {
		t.Fatalf("events=%d status=%v", len(h.events), h.status)
	}
	// archive removes it from the plugin
	if err := e.lib.Archive("go-race", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "go-race")); !os.IsNotExist(err) {
		t.Fatalf("archived skill still in plugin: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "archive", "go-race", "SKILL.md")); err != nil {
		t.Fatalf("archive keeps files: %v", err)
	}
	if err := e.lib.Restore("go-race"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "go-race", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

func TestZeroFootprint(t *testing.T) {
	// Everything the extension writes must live under Storage().
	e, h := newExt(t, `{"promotion":"always_bypass","minEvidence":1}`)
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	if _, _, err := e.submit(newCand("zero-foot", "s1")); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(home)
	if len(ents) != 0 {
		t.Fatalf("wrote outside storage: %v", ents)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "library", "zero-foot", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

func completeJSON(v any) func(extapi.CompleteRequest) (extapi.CompleteResponse, error) {
	return func(extapi.CompleteRequest) (extapi.CompleteResponse, error) {
		b, _ := json.Marshal(v)
		return extapi.CompleteResponse{Text: "```json\n" + string(b) + "\n```"}, nil
	}
}

func TestDistillReviewQueue(t *testing.T) {
	e, h := newExt(t, `{"minTurns":1}`)
	tr := filepath.Join(t.TempDir(), "t.jsonl")
	_ = os.WriteFile(tr, []byte("user: tests are racy\nassistant: ran go test -race and fixed it\n"+strings.Repeat("filler line of transcript\n", 80)), 0o644)
	e.OnHook(context.Background(), h, model.HookEvent{Name: "Stop", Transcript: tr}, "s1")
	e.OnHook(context.Background(), h, model.HookEvent{Name: "Stop", Transcript: tr}, "s1") // same session replaces
	if q := e.lib.Queue(); len(q) != 1 || q[0].Transcript != tr {
		t.Fatalf("queue: %+v", q)
	}
	h.complete = completeJSON(map[string]any{"skills": []any{map[string]any{"name": "go-race", "description": "Run the race detector", "body": goodBody, "evidence": []string{"ran go test -race and fixed it"}}}})
	n, err := e.Distill(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if !strings.Contains(h.reqs[0].Prompt, "ran go test -race") || h.reqs[0].Model != "claude:haiku" || !h.reqs[0].ReadOnly {
		t.Fatalf("req: %+v", h.reqs[0])
	}
	p := e.lib.Candidates(StatusPending)
	if len(p) != 1 || p[0].Name != "go-race" || len(e.lib.Skills()) != 0 || len(e.lib.Queue()) != 0 {
		t.Fatalf("pending=%+v skills=%v queue=%v", p, e.lib.Skills(), e.lib.Queue())
	}
	// panel adopt (with edit)
	args, _ := json.Marshal(map[string]any{"id": p[0].ID, "edit": map[string]any{"body": goodBody + "3. Re-run.\n"}})
	if _, err := e.HandlePanel(context.Background(), PanelID, "adopt", args); err != nil {
		t.Fatal(err)
	}
	c, _ := e.lib.Content("go-race")
	if !strings.Contains(c, "3. Re-run.") || len(e.lib.Skills()) != 1 {
		t.Fatalf("content: %s", c)
	}
	if !strings.Contains(e.lib.Changelog(), "adopted new go-race v1 (user)") {
		t.Fatalf("changelog: %s", e.lib.Changelog())
	}
}

func TestDistillBypassMergesEvidence(t *testing.T) {
	e, h := newExt(t, `{"promotion":"always_bypass","minEvidence":2}`)
	h.complete = completeJSON(map[string]any{"skills": []any{map[string]any{"name": "go-race", "description": "Run the race detector", "body": goodBody, "evidence": []string{"ok"}}}})
	for _, s := range []model.ID{"s1"} {
		_ = e.lib.Enqueue(QueueEntry{Session: s, Result: "did the thing", Source: "task"})
	}
	if n, _ := e.Distill(context.Background()); n != 1 || len(e.lib.Skills()) != 0 {
		t.Fatalf("one evidence must stay pending: n=%d skills=%v", n, e.lib.Skills())
	}
	_ = e.lib.Enqueue(QueueEntry{Session: "s2", Result: "again", Source: "task"})
	if n, _ := e.Distill(context.Background()); n != 1 {
		t.Fatalf("n=%d", n)
	}
	// second sighting merged into the pending candidate and... (bypass applies on submit of the merged one)
	if sk := e.lib.Skills(); len(sk) != 1 || sk[0].Name != "go-race" {
		t.Fatalf("expected auto-promotion after 2nd distinct evidence, skills=%v pending=%v", sk, e.lib.Candidates(StatusPending))
	}
	if !strings.Contains(e.lib.Changelog(), "(bypass)") {
		t.Fatal(e.lib.Changelog())
	}
}

func TestDistillDropsUnsafeAndRetries(t *testing.T) {
	e, h := newExt(t, `{"promotion":"always_bypass","minEvidence":1}`)
	_ = e.lib.Enqueue(QueueEntry{Session: "s1", Result: "x", Source: "task"})
	h.complete = completeJSON(map[string]any{"skills": []any{map[string]any{"name": "leaky", "description": "d", "body": "password=hunter2hunter2", "evidence": []string{"e"}}}})
	if n, _ := e.Distill(context.Background()); n != 0 || len(e.lib.Skills()) != 0 || len(e.lib.Candidates("")) != 0 {
		t.Fatalf("unsafe skill must be dropped, n=%d", n)
	}
	if !strings.Contains(e.lib.Changelog(), "rejected by scan: leaky") {
		t.Fatal(e.lib.Changelog())
	}
	// model failure keeps the entry, dropped after 3 attempts
	_ = e.lib.Enqueue(QueueEntry{Session: "s2", Result: "x", Source: "task"})
	h.complete = func(extapi.CompleteRequest) (extapi.CompleteResponse, error) {
		return extapi.CompleteResponse{}, os.ErrDeadlineExceeded
	}
	for i := 1; i <= 3; i++ {
		_, err := e.Distill(context.Background())
		if err == nil {
			t.Fatal("expected error")
		}
		if want := 1; i < 3 && len(e.lib.Queue()) != want {
			t.Fatalf("attempt %d: queue %d", i, len(e.lib.Queue()))
		}
	}
	if len(e.lib.Queue()) != 0 {
		t.Fatal("entry should be dropped after 3 attempts")
	}
}

func TestUsageTrackingFromHooks(t *testing.T) {
	e, h := newExt(t, "")
	c, _ := e.lib.AddCandidate(newCand("go-race", "s1"))
	_, _ = e.lib.Adopt(c.ID, nil, "user")
	ctx := context.Background()
	raw := func(skill string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"tool_name": "Skill", "tool_input": map[string]any{"skill": skill}})
		return b
	}
	e.OnHook(ctx, h, model.HookEvent{Name: "PostToolUse", Tool: "Skill", Raw: raw("cce-skills:go-race")}, "s9")
	e.OnHook(ctx, h, model.HookEvent{Name: "PostToolUse", Tool: "Skill", Raw: raw("other-plugin:go-race")}, "s9") // not ours
	e.OnHook(ctx, h, model.HookEvent{Name: "PostToolUse", Tool: "Skill", Raw: raw("unknown")}, "s9")
	e.OnHook(ctx, h, model.HookEvent{Name: "PostToolUse", Tool: "Bash", Raw: raw("go-race")}, "s9")
	e.OnHook(ctx, h, model.HookEvent{Name: "UserPromptSubmit", Prompt: "不對，改回去"}, "s9")
	e.OnHook(ctx, h, model.HookEvent{Name: "UserPromptSubmit", Prompt: "不對"}, "other-session") // no skill used there
	if _, err := e.Feedback("s9", "go-race", true, "nice"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Feedback("s9", "nope", true, ""); err == nil {
		t.Fatal("unknown skill should error")
	}
	st := e.Stats()["go-race"]
	if st.Uses != 1 || st.Corrections != 1 || st.Helpful != 1 {
		t.Fatalf("stats: %+v", st)
	}
}

func TestComputeStatsScoreAndDecay(t *testing.T) {
	now := time.Now()
	ev := []UsageEvent{
		{Time: now, Skill: "a", Type: UseInvoke}, {Time: now, Skill: "a", Type: UseHelpful},
		{Time: now, Skill: "b", Type: UseInvoke}, {Time: now, Skill: "b", Type: UseInvoke},
		{Time: now, Skill: "b", Type: UseUnhelpful}, {Time: now, Skill: "b", Type: UseCorrect},
	}
	st := ComputeStats(ev, now)
	if s := st["a"].Score; s != 1 {
		t.Fatalf("a score %v", s)
	}
	if s := st["b"].Score; s != 0 {
		t.Fatalf("b score %v", s)
	}
	old := []UsageEvent{{Time: now.AddDate(0, 0, -60), Skill: "c", Type: UseInvoke}, {Time: now.AddDate(0, 0, -60), Skill: "c", Type: UseUnhelpful}}
	if st := ComputeStats(old, now); st["c"].Uses != 1 || st["c"].LastUsed.IsZero() {
		t.Fatalf("%+v", st["c"])
	}
}

func TestReflectRevisionPolicies(t *testing.T) {
	for _, tc := range []struct {
		settings string
		wantLive int // version after reflect
		pending  int
	}{
		{`{"promotion":"review"}`, 1, 1},
		{`{"promotion":"review","revisionPromotion":"always_bypass"}`, 2, 0},
		{`{"promotion":"always_bypass","revisionPromotion":"review"}`, 1, 1},
	} {
		e, h := newExt(t, tc.settings)
		c, _ := e.lib.AddCandidate(newCand("go-race", "s1"))
		_, _ = e.lib.Adopt(c.ID, nil, "user")
		_ = e.lib.RecordUsage(UsageEvent{Skill: "go-race", Type: UseInvoke, Session: "s1"})
		_ = e.lib.RecordUsage(UsageEvent{Skill: "go-race", Type: UseUnhelpful, Session: "s1", Note: "forgot -count=1"})
		newBody := strings.Replace(goodBody, "go test -race ./...", "go test -race -count=1 ./...", 1)
		h.complete = completeJSON(map[string]any{"revise": true, "description": "Run the race detector on Go packages", "body": newBody, "reason": "cache hid the race"})
		n, err := e.Reflect(context.Background())
		if err != nil || n != 1 {
			t.Fatalf("%s: n=%d err=%v", tc.settings, n, err)
		}
		var m Meta
		for _, mm := range e.lib.Skills() {
			m = mm
		}
		if m.Version != tc.wantLive {
			t.Fatalf("%s: version %d want %d", tc.settings, m.Version, tc.wantLive)
		}
		p := e.lib.Candidates(StatusPending)
		if len(p) != tc.pending {
			t.Fatalf("%s: pending %d", tc.settings, len(p))
		}
		if tc.pending == 1 {
			if p[0].Kind != KindRevision || !strings.Contains(p[0].Diff, "+1. Run go test -race -count=1") || !strings.Contains(p[0].Diff, "-1. Run go test -race ./...") {
				t.Fatalf("diff: %s", p[0].Diff)
			}
			// a second reflect doesn't stack another revision, and with no new usage does nothing
			if n, _ := e.Reflect(context.Background()); n != 0 {
				t.Fatal("no stacking")
			}
			if _, err := e.lib.Adopt(p[0].ID, nil, "user"); err != nil {
				t.Fatal(err)
			}
		}
		// history keeps v1, rollback restores it as v3
		if _, err := os.Stat(filepath.Join(h.dir, "library", "go-race", "history", "v1.md")); err != nil {
			t.Fatal(err)
		}
		rb, err := e.lib.Rollback("go-race", 1)
		if err != nil || rb.Version != 3 {
			t.Fatalf("rollback: %+v %v", rb, err)
		}
		cur, _ := e.lib.Content("go-race")
		if strings.Contains(cur, "-count=1") {
			t.Fatalf("rollback content: %s", cur)
		}
		// reflection time moved: nothing new, nothing to do
		h.reqs = nil
		if n, _ := e.Reflect(context.Background()); n != 0 || len(h.reqs) != 0 {
			t.Fatalf("expected no reflection without new usage (reqs=%d)", len(h.reqs))
		}
	}
}

func TestReflectNoRevisionAndNoChange(t *testing.T) {
	e, h := newExt(t, "")
	c, _ := e.lib.AddCandidate(newCand("go-race", "s1"))
	_, _ = e.lib.Adopt(c.ID, nil, "user")
	_ = e.lib.RecordUsage(UsageEvent{Skill: "go-race", Type: UseHelpful})
	h.complete = completeJSON(map[string]any{"revise": false})
	if n, _ := e.Reflect(context.Background()); n != 0 {
		t.Fatal("revise=false")
	}
	if _, err := e.lib.AddCandidate(Candidate{Kind: KindRevision, Name: "go-race", Description: "Run the race detector on Go packages", Body: goodBody}); err == nil {
		t.Fatal("identical revision must be refused")
	}
}

func TestArchiveStale(t *testing.T) {
	e, _ := newExt(t, "")
	base := time.Now()
	e.now, e.lib.now = func() time.Time { return base }, func() time.Time { return base }
	for _, n := range []string{"old-one", "bad-one", "good-one"} {
		c, _ := e.lib.AddCandidate(newCand(n, "s1"))
		_, _ = e.lib.Adopt(c.ID, nil, "user")
	}
	_ = e.lib.RecordUsage(UsageEvent{Skill: "good-one", Type: UseInvoke, Time: base})
	for i := 0; i < 3; i++ {
		_ = e.lib.RecordUsage(UsageEvent{Skill: "bad-one", Type: UseUnhelpful, Time: base})
	}
	// 31 days later: old-one never used, good-one used long ago too -> refresh good-one
	later := base.AddDate(0, 0, 31)
	e.now = func() time.Time { return later }
	_ = e.lib.RecordUsage(UsageEvent{Skill: "good-one", Type: UseInvoke, Time: later.Add(-time.Hour)})
	_ = e.lib.RecordUsage(UsageEvent{Skill: "good-one", Type: UseHelpful, Time: later.Add(-time.Hour)})
	names, err := e.ArchiveStale()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(names, ",")
	if !strings.Contains(got, "old-one") || !strings.Contains(got, "bad-one") || strings.Contains(got, "good-one") {
		t.Fatalf("archived: %s", got)
	}
	if len(e.lib.Skills()) != 1 || len(e.lib.Archived()) != 2 {
		t.Fatalf("live=%d archived=%d", len(e.lib.Skills()), len(e.lib.Archived()))
	}
	arch := e.lib.Archived()
	for _, m := range arch {
		if m.ArchiveReason == "" {
			t.Fatal("reason missing")
		}
	}
	// low score archives within the window as well
	e2, _ := newExt(t, `{"minScore":0.5}`)
	c, _ := e2.lib.AddCandidate(newCand("meh", "s1"))
	_, _ = e2.lib.Adopt(c.ID, nil, "user")
	for i := 0; i < 3; i++ {
		_ = e2.lib.RecordUsage(UsageEvent{Skill: "meh", Type: UseUnhelpful, Time: time.Now()})
	}
	if names, _ := e2.ArchiveStale(); len(names) != 1 {
		t.Fatalf("low score: %v", names)
	}
}

func TestTaskAndDefectEventsEnqueue(t *testing.T) {
	e, h := newExt(t, "")
	tk, _ := json.Marshal(model.Task{ID: "t-1", Title: "fix logout", Goal: "g", Result: "done it", State: model.TaskDone, Session: "s1"})
	h.evCh <- model.Event{Kind: model.EvTask, Data: tk}
	pending, _ := json.Marshal(model.Task{ID: "t-2", State: model.TaskRunning})
	h.evCh <- model.Event{Kind: model.EvTask, Data: pending}
	d, _ := json.Marshal(map[string]any{"type": "defect.recurring", "id": "d-1", "tags": []string{"race"}, "module": "auth", "symptom": "401", "cause": "no lock"})
	h.evCh <- model.Event{Kind: model.EvExtension, Source: "ext.rootcause", Data: d}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(e.lib.Queue()) < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	q := e.lib.Queue()
	if len(q) != 2 || q[0].Task != "t-1" || q[0].Source != "task" || q[1].Source != "defect" {
		t.Fatalf("queue: %+v", q)
	}
}

func TestProposeToolAndValidation(t *testing.T) {
	e, h := newExt(t, "")
	var propose extapi.MCPTool
	for _, tl := range e.Manifest().Contributes.MCPTools {
		if tl.Name == "propose" {
			propose = tl
		}
	}
	in, _ := json.Marshal(map[string]any{"name": "Bad Name", "description": "d", "body": goodBody})
	if _, err := propose.Handle(context.Background(), h, "s1", in); err == nil {
		t.Fatal("invalid name must fail")
	}
	in, _ = json.Marshal(map[string]any{"name": "good-name", "description": "d", "body": goodBody})
	out, err := propose.Handle(context.Background(), h, "s1", in)
	if err != nil || out.(map[string]any)["status"] != StatusPending {
		t.Fatalf("%v %v", out, err)
	}
	if _, err := propose.Handle(context.Background(), h, "s1", in); err != nil { // merges evidence into same candidate
		t.Fatal(err)
	}
	if got := e.lib.Candidates(StatusPending); len(got) != 1 {
		t.Fatalf("pending %d", len(got))
	}
	if err := e.lib.Reject(e.lib.Candidates(StatusPending)[0].ID, "no", "user"); err != nil || len(e.lib.Candidates(StatusPending)) != 0 {
		t.Fatalf("reject: %v", err)
	}
}

func TestOverlapsAndManifest(t *testing.T) {
	e, _ := newExt(t, "")
	for _, n := range []string{"race-a", "race-b"} {
		c, _ := e.lib.AddCandidate(newCand(n, "s1"))
		_, _ = e.lib.Adopt(c.ID, nil, "user")
	}
	if o := e.Overlaps(0.6); len(o) != 1 {
		t.Fatalf("overlaps: %+v", o)
	}
	m := e.Manifest()
	if m.ID != ExtID || len(m.Contributes.MCPTools) != 3 || len(m.Contributes.Panels[0].Assets["index.html"]) == 0 || !json.Valid(m.Contributes.Settings) {
		t.Fatalf("manifest: %+v", m)
	}
}

func mkItems(users int, textLen int) []model.OutputItem {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var items []model.OutputItem
	for i := 0; i < users; i++ {
		ts := base.Add(time.Duration(i) * time.Minute)
		items = append(items,
			model.OutputItem{Kind: model.OutUser, Time: ts, Text: "please do step " + strings.Repeat("u", textLen)},
			model.OutputItem{Kind: model.OutTool, Time: ts.Add(time.Second), Tool: &model.ToolCall{Name: "Bash", Summary: strings.Repeat("x", 1000)}},
			model.OutputItem{Kind: model.OutAssistant, Time: ts.Add(2 * time.Second), Text: "done " + strings.Repeat("a", textLen)})
	}
	return items
}

func TestQueueDedupePerSessionAndMinTurns(t *testing.T) {
	e, h := newExt(t, `{"minTurns":3}`)
	ctx := context.Background()
	stop := func(s model.ID) { e.OnHook(ctx, h, model.HookEvent{Name: "Stop"}, s) }
	stop("a")
	stop("a")
	if len(e.lib.Queue()) != 0 {
		t.Fatalf("below minTurns must not enqueue: %+v", e.lib.Queue())
	}
	stop("a")
	stop("a") // 4th turn: still one entry for the session
	stop("b")
	if q := e.lib.Queue(); len(q) != 1 || q[0].Session != "a" {
		t.Fatalf("queue: %+v", q)
	}
	// SessionEnd queues a session with leftover turns, replacing its entry.
	e.OnHook(ctx, h, model.HookEvent{Name: "SessionEnd"}, "b")
	e.OnHook(ctx, h, model.HookEvent{Name: "SessionEnd"}, "c") // no turns: ignored
	q := e.lib.Queue()
	if len(q) != 2 || q[1].Session != "b" || q[1].Source != "hook:SessionEnd" {
		t.Fatalf("queue: %+v", q)
	}
	e.OnHook(ctx, h, model.HookEvent{Name: "Stop"}, "a")
	if q := e.lib.Queue(); len(q) != 2 || q[0].Source != "hook:Stop" {
		t.Fatalf("session a must stay one entry: %+v", q)
	}
}

func TestCondenseCapAndToolTruncation(t *testing.T) {
	items := mkItems(40, 600)
	text, turns, last := Condense(items, time.Time{}, maxMaterialChars)
	if n := len([]rune(text)); n > maxMaterialChars || n < maxMaterialChars/2 {
		t.Fatalf("len=%d", n)
	}
	if turns != 40 || last.IsZero() {
		t.Fatalf("turns=%d last=%v", turns, last)
	}
	if strings.Contains(text, strings.Repeat("x", 300)) {
		t.Fatal("tool output must be truncated to ~200 chars")
	}
	if !strings.Contains(text, "TOOL Bash: ") {
		t.Fatal(text[:200])
	}
	// newest items survive the cap
	if !strings.Contains(text, "please do step") || strings.Count(text, "USER:") >= 40 {
		t.Fatal("cap should drop the oldest items")
	}
	// since filter
	_, turns, _ = Condense(items, items[len(items)-4].Time, maxMaterialChars)
	if turns != 1 {
		t.Fatalf("since: turns=%d", turns)
	}
}

func TestSkipTrivialMaterial(t *testing.T) {
	e, h := newExt(t, "")
	h.out = map[model.ID][]model.OutputItem{"s1": mkItems(2, 2000), "s2": mkItems(3, 50), "s3": mkItems(4, 600)}
	for _, s := range []model.ID{"s1", "s2", "s3"} {
		_ = e.lib.Enqueue(QueueEntry{Session: s, Source: "hook:SessionEnd"})
	}
	h.complete = completeJSON(map[string]any{"skills": []any{}})
	if _, err := e.Distill(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.reqs) != 1 {
		t.Fatalf("only s3 is substantial, got %d model calls", len(h.reqs))
	}
	if len(e.lib.Queue()) != 0 {
		t.Fatal("skipped entries must leave the queue")
	}
	if len(h.reqs[0].Prompt) > maxMaterialChars+len(distillSystem)+2000 {
		t.Fatalf("prompt too long: %d", len(h.reqs[0].Prompt))
	}
}

func TestOffsetOnlyNewMaterial(t *testing.T) {
	e, h := newExt(t, "")
	h.complete = completeJSON(map[string]any{"skills": []any{}})
	items := mkItems(5, 400)
	h.out = map[model.ID][]model.OutputItem{"s1": items}
	_ = e.lib.Enqueue(QueueEntry{Session: "s1", Source: "hook:Stop"})
	if _, err := e.Distill(context.Background()); err != nil || len(h.reqs) != 1 {
		t.Fatalf("err=%v reqs=%d", err, len(h.reqs))
	}
	// nothing new: skipped without a model call
	_ = e.lib.Enqueue(QueueEntry{Session: "s1", Source: "hook:Stop"})
	_, _ = e.Distill(context.Background())
	if len(h.reqs) != 1 {
		t.Fatalf("no new material must not call the model, reqs=%d", len(h.reqs))
	}
	// new items only
	more := mkItems(4, 500)
	for i := range more {
		more[i].Time = more[i].Time.Add(24 * time.Hour)
		if more[i].Kind == model.OutUser {
			more[i].Text = "NEWMARK " + more[i].Text
		}
	}
	h.out["s1"] = append(append([]model.OutputItem{}, items...), more...)
	_ = e.lib.Enqueue(QueueEntry{Session: "s1", Source: "hook:Stop"})
	_, _ = e.Distill(context.Background())
	if len(h.reqs) != 2 || !strings.Contains(h.reqs[1].Prompt, "NEWMARK") || strings.Contains(h.reqs[1].Prompt, "step "+strings.Repeat("u", 400)+"\n") {
		t.Fatalf("second run must contain only new material (reqs=%d)", len(h.reqs))
	}
}

func TestRawTranscriptOffsetAndTokens(t *testing.T) {
	e, h := newExt(t, "")
	h.complete = func(extapi.CompleteRequest) (extapi.CompleteResponse, error) {
		return extapi.CompleteResponse{Text: `{"skills":[]}`, Usage: extapi.Usage{InputTokens: 100, OutputTokens: 20}}, nil
	}
	tr := filepath.Join(t.TempDir(), "t.jsonl")
	first := strings.Repeat("OLDLINE\n", 400)
	_ = os.WriteFile(tr, []byte(first), 0o644)
	_ = e.lib.Enqueue(QueueEntry{Session: "r1", Transcript: tr, Source: "hook:Stop"})
	if _, err := e.Distill(context.Background()); err != nil || len(h.reqs) != 1 {
		t.Fatalf("err=%v reqs=%d", err, len(h.reqs))
	}
	if off := e.sessionState("r1").Offset; off != int64(len(first)) {
		t.Fatalf("offset=%d", off)
	}
	f, _ := os.OpenFile(tr, os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString(strings.Repeat("NEWLINE\n", 300))
	f.Close()
	_ = e.lib.Enqueue(QueueEntry{Session: "r1", Transcript: tr, Source: "hook:Stop"})
	_, _ = e.Distill(context.Background())
	if strings.Contains(h.reqs[1].Prompt, "OLDLINE") || !strings.Contains(h.reqs[1].Prompt, "NEWLINE") {
		t.Fatal("second run must read only bytes after the saved offset")
	}
	ti := e.TokenInfo()["stats"].(TokenStats)
	if ti.Total != 240 || ti.Runs != 2 || ti.LastRun != 120 {
		t.Fatalf("tokens: %+v", ti)
	}
	if estimateTokens(strings.Repeat("a", 35)) != 10 {
		t.Fatal("chars/3.5 heuristic")
	}
}

func TestEstimateNext(t *testing.T) {
	e, h := newExt(t, "")
	h.out = map[model.ID][]model.OutputItem{"s1": mkItems(4, 600)}
	if e.EstimateNext() != 0 {
		t.Fatal("empty queue")
	}
	_ = e.lib.Enqueue(QueueEntry{Session: "s1", Source: "hook:SessionEnd"})
	if n := e.EstimateNext(); n < 1000 || n > 8000 {
		t.Fatalf("estimate %d", n)
	}
}
