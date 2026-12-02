package rootcause

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

type fakeHost struct {
	extapi.Host
	dir      string
	mu       sync.Mutex
	notices  []model.OutputItem
	sent     []string
	events   []model.Event
	settings string
	models   []extapi.AgentInfo
	sess     model.Session
	complete func(extapi.CompleteRequest) (extapi.CompleteResponse, error)
	lastReq  extapi.CompleteRequest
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

func (u *fakeUI) Notify(model.Notification)                             {}
func (u *fakeUI) SetStatus(string, string)                              {}
func (u *fakeUI) Post(string, any) error                                { return nil }
func (u *fakeUI) Confirm(context.Context, string, string) (bool, error) { return true, nil }
func (u *fakeUI) Decorate(_ model.ID, it model.OutputItem) {
	u.mu.Lock()
	u.notices = append(u.notices, it)
	u.mu.Unlock()
}

type fakeEv fakeHost

func (f *fakeEv) Subscribe(...model.EventKind) (<-chan model.Event, func()) {
	return make(chan model.Event), func() {}
}
func (f *fakeEv) Publish(ev model.Event) { f.events = append(f.events, ev) }

type fakeSess fakeHost

func (s *fakeSess) List() []model.Session              { return nil }
func (s *fakeSess) Get(model.ID) (model.Session, bool) { return s.sess, s.sess.ID != "" }
func (s *fakeSess) Send(_ model.ID, text string, _ bool) error {
	s.sent = append(s.sent, text)
	return nil
}
func (s *fakeSess) Output(model.ID, int) []model.OutputItem { return nil }

type fakeAgents fakeHost

func (a *fakeAgents) List(context.Context) ([]extapi.AgentInfo, error) { return a.models, nil }
func (a *fakeAgents) Complete(_ context.Context, r extapi.CompleteRequest) (extapi.CompleteResponse, error) {
	a.lastReq = r
	if a.complete != nil {
		return a.complete(r)
	}
	return extapi.CompleteResponse{}, nil
}

func newExt(t *testing.T, settings string) (*Ext, *fakeHost) {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	h := &fakeHost{dir: t.TempDir(), settings: settings}
	e := New()
	if err := e.Activate(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	return e, h
}

func hasRule(d Detection, rule string) bool {
	for _, f := range d.Findings {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

func TestDetectorHeuristics(t *testing.T) {
	cases := []struct {
		name, diff, rule string
		surface          bool
	}{
		{"js empty catch", "+++ b/a.js\n@@\n+try {\n+  run()\n+} catch (e) {\n+}\n", RuleSwallow, true},
		{"python except pass", "+++ b/a.py\n@@\n+try:\n+    run()\n+except Exception:\n+    pass\n", RuleSwallow, true},
		{"promise catch noop", "+++ b/a.ts\n@@\n+load().catch(() => {})\n", RuleSwallow, true},
		{"go ignore err", "+++ b/a.go\n@@\n+if err != nil {\n+}\n", RuleSwallow, true},
		{"go skip test", "+++ b/a_test.go\n@@\n+\tt.Skip(\"flaky\")\n", RuleTestSkip, true},
		{"jest skip", "+++ b/a.test.ts\n@@\n+it.skip('x', () => {})\n", RuleTestSkip, true},
		{"assert removed", "+++ b/a_test.go\n@@\n-\trequire.Equal(t, 3, n)\n-\trequire.NoError(t, err)\n+\t_ = n\n", RuleTestSkip, true},
		{"assert commented", "+++ b/test_a.py\n@@\n+# assert x == 1\n", RuleTestSkip, true},
		{"sleep", "+++ b/a.go\n@@\n+\ttime.Sleep(500 * time.Millisecond)\n", RuleRetry, false},
		{"special case id", "+++ b/a.go\n@@\n+\tif id == \"5f3a9c2e-1b\" {\n", RuleSpecial, false},
		{"magic number", "+++ b/a.go\n@@\n-\ttimeout := 30\n+\ttimeout := 120\n", RuleMagic, false},
		{"log downgrade", "+++ b/a.go\n@@\n-\tlog.Error(\"boom\", err)\n+\tlog.Warn(\"boom\", err)\n", RuleLogDown, false},
	}
	for _, c := range cases {
		d := Detect(c.diff, 0)
		if !hasRule(d, c.rule) {
			t.Errorf("%s: rule %s not found: %+v", c.name, c.rule, d.Findings)
		}
		if d.Surface != c.surface {
			t.Errorf("%s: surface=%v want %v (score %d)", c.name, d.Surface, c.surface, d.Score)
		}
	}
}

func TestDetectorNullGuardsAccumulate(t *testing.T) {
	one := "+++ b/a.go\n@@\n+\tif u == nil {\n+\t\treturn\n+\t}\n"
	d := Detect(one, 0)
	if !hasRule(d, RuleNullGuard) || d.Surface {
		t.Fatalf("one guard should be low-weight: %+v", d)
	}
	three := one + "+\tif u.Org == nil {\n+\t}\n+\tif u.Org.Name == nil {\n+\t}\n"
	d = Detect(three, 0)
	if d.Score != 2 {
		t.Fatalf("score %d", d.Score)
	}
	d = Detect(three+"+\ttime.Sleep(1)\n", 0)
	if !d.Surface {
		t.Fatalf("guards + sleep should be surface: %+v", d)
	}
}

func TestDetectorCleanRefactor(t *testing.T) {
	diff := "+++ b/auth/rotate.go\n@@\n-\tmu.Lock()\n+\tmu.Lock()\n+\tdefer mu.Unlock()\n+\ttokens[id] = next\n"
	d := Detect(diff, 0)
	if d.Surface || len(d.Findings) != 0 {
		t.Fatalf("clean diff flagged: %+v", d)
	}
}

func editRaw(file, old, nw string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"tool_name": "Edit", "tool_input": map[string]any{"file_path": file, "old_string": old, "new_string": nw}})
	return b
}

func TestPostToolUseReminderOnceAndStop(t *testing.T) {
	e, h := newExt(t, "")
	ctx := context.Background()
	ev := model.HookEvent{Name: "PostToolUse", Tool: "Edit", Raw: editRaw("a.js", "run()", "try { run() } catch (e) {\n}")}
	e.OnHook(ctx, h, ev, "s-1")
	if len(h.notices) != 1 || h.notices[0].Kind != model.OutNotice || h.notices[0].Source != ExtID || !strings.Contains(h.notices[0].Text, "吞掉例外") {
		t.Fatalf("notices: %+v", h.notices)
	}
	e.OnHook(ctx, h, ev, "s-1") // same finding set again -> duplicate edit adds a second hit, but sig differs? still only reminds on new signature
	n := len(h.notices)
	e.OnHook(ctx, h, model.HookEvent{Name: "Stop"}, "s-1")
	if len(h.notices) < n {
		t.Fatal("notices shrank")
	}
	if len(h.sent) != 0 {
		t.Fatalf("enforce off must not send: %v", h.sent)
	}
}

func TestReminderDisabledAndSkip(t *testing.T) {
	e, h := newExt(t, `{"reminders":false}`)
	e.OnHook(context.Background(), h, model.HookEvent{Name: "PostToolUse", Tool: "Edit", Raw: editRaw("a.js", "x", "catch (e) {}")}, "s")
	if len(h.notices) != 0 {
		t.Fatal("reminders disabled")
	}
	e2, h2 := newExt(t, "")
	_ = e2.cmdSkip(context.Background(), h2, extapi.CommandContext{Session: "s"})
	e2.OnHook(context.Background(), h2, model.HookEvent{Name: "PostToolUse", Tool: "Edit", Raw: editRaw("a.js", "x", "catch (e) {}")}, "s")
	if len(h2.notices) != 0 {
		t.Fatal("skipped session")
	}
}

func TestSkipPaths(t *testing.T) {
	e, h := newExt(t, `{"skipPaths":["vendor/"]}`)
	e.OnHook(context.Background(), h, model.HookEvent{Name: "PostToolUse", Tool: "Edit", Raw: editRaw("vendor/x.js", "x", "catch (e) {}")}, "s")
	if len(h.notices) != 0 {
		t.Fatal("vendor edits ignored")
	}
}

func TestEnforceModeLimitsNudges(t *testing.T) {
	e, h := newExt(t, `{"enforce":true,"maxBlocks":2}`)
	ctx := context.Background()
	for i := 0; i < 4; i++ {
		e.OnHook(ctx, h, model.HookEvent{Name: "PostToolUse", Tool: "Edit", Raw: editRaw("a.js", "x", "catch (e) {}")}, "s")
		e.OnHook(ctx, h, model.HookEvent{Name: "Stop"}, "s")
	}
	if len(h.sent) != 2 {
		t.Fatalf("nudges = %d, want 2 (maxBlocks)", len(h.sent))
	}
}

func TestRepeatedFixAndRecurrenceReminder(t *testing.T) {
	e, h := newExt(t, "")
	ctx := context.Background()
	if _, err := e.Record("s-0", Report{Symptom: "concurrent logout returns 401 intermittently", Cause: "token refresh without lock", Tags: []string{"race"}, Files: []string{"auth/rotate.go"}}); err != nil {
		t.Fatal(err)
	}
	e.OnHook(ctx, h, model.HookEvent{Name: "UserPromptSubmit", Prompt: "fix the bug: concurrent logout returns 401 intermittently, token refresh"}, "s")
	clean := editRaw("auth/rotate.go", "a", "b")
	e.OnHook(ctx, h, model.HookEvent{Name: "PostToolUse", Tool: "Edit", Raw: clean}, "s")
	e.OnHook(ctx, h, model.HookEvent{Name: "Stop", Message: "fixed token refresh"}, "s")
	first := len(h.notices)
	e.OnHook(ctx, h, model.HookEvent{Name: "PostToolUse", Tool: "Edit", Raw: editRaw("auth/rotate.go", "b", "c")}, "s")
	e.OnHook(ctx, h, model.HookEvent{Name: "Stop"}, "s")
	if len(h.notices) <= first && first == 0 {
		t.Fatal("expected a recurrence/repeat reminder")
	}
	var txt string
	for _, n := range h.notices {
		txt += n.Text
	}
	if !strings.Contains(txt, "第二次") && !strings.Contains(txt, "舊案例") {
		t.Fatalf("notices lack repeat/recurrence text: %q", txt)
	}
}

func TestAssessDepth(t *testing.T) {
	d, miss := AssessDepth(Report{Symptom: "401"}, 3)
	if d != 0 || len(miss) != 3 {
		t.Fatalf("d=%v miss=%v", d, miss)
	}
	r := Report{Symptom: "401", Cause: "no lock", Mechanism: "two refreshes race", WhyPossible: "api allows concurrent", WhyNotCaught: "no race test"}
	if d, miss = AssessDepth(r, 3); d != 3 || len(miss) != 0 {
		t.Fatalf("d=%v miss=%v", d, miss)
	}
	r.Siblings, r.Prevention = []string{"a.go"}, "go test -race"
	if d, _ = AssessDepth(r, 4); d != 4 {
		t.Fatalf("d=%v", d)
	}
	// Skipping a level does not count.
	if d, _ = AssessDepth(Report{Symptom: "x", Mechanism: "m"}, 3); d != 0 {
		t.Fatalf("gap should stop ladder, got %v", d)
	}
	// keyword fallback from the fix summary
	if d, _ = AssessDepth(Report{Symptom: "x", FixSummary: "root cause: wrong index"}, 3); d != 1 {
		t.Fatalf("d=%v", d)
	}
}

func TestKBSearchBM25(t *testing.T) {
	kb := OpenKB(t.TempDir())
	add := func(sym, cause string, tags ...string) {
		if err := kb.Add(Defect{ID: model.NewID("d"), Symptom: sym, Cause: cause, Tags: tags}); err != nil {
			t.Fatal(err)
		}
	}
	add("login returns 401 under concurrent logout", "token refresh race", "race", "auth")
	add("image upload times out on large files", "proxy body limit", "timeout")
	add("併發登出時偶發 401", "token 刷新沒有加鎖", "競態")
	hits := kb.Search("401 concurrent logout", 5)
	if len(hits) == 0 || hits[0].Defect.Symptom != "login returns 401 under concurrent logout" {
		t.Fatalf("hits: %+v", hits)
	}
	if h2 := kb.Search("上傳 timeout", 5); len(h2) == 0 || h2[0].Defect.Cause != "proxy body limit" {
		t.Fatalf("hits2: %+v", h2)
	}
	cj := kb.Search("登出 401 刷新", 5)
	if len(cj) == 0 || cj[0].Defect.Cause != "token 刷新沒有加鎖" {
		t.Fatalf("cjk: %+v", cj)
	}
	if got := kb.Search("zzzz-unrelated", 5); len(got) != 0 {
		t.Fatalf("unrelated: %+v", got)
	}
	// persistence
	kb2 := OpenKB(kb.path[:len(kb.path)-len("defects.jsonl")])
	if len(kb2.All()) != 3 {
		t.Fatalf("reload: %d", len(kb2.All()))
	}
	if kb.CountTag("RACE") != 1 {
		t.Fatal("CountTag")
	}
}

func TestAnalyzeAndRecordTools(t *testing.T) {
	e, h := newExt(t, `{"skeptic":false}`)
	h.sess = model.Session{ID: "s", Agent: model.AgentClaude, Model: "opus"}
	var analyze, record, search extapi.MCPTool
	for _, tl := range e.Manifest().Contributes.MCPTools {
		switch tl.Name {
		case "analyze":
			analyze = tl
		case "record":
			record = tl
		case "search":
			search = tl
		}
	}
	diff := "+++ b/a.js\n@@\n+} catch (e) {}\n"
	in, _ := json.Marshal(Report{Symptom: "crash on save", FixSummary: "wrapped in try/catch", Diff: diff})
	out, err := analyze.Handle(context.Background(), h, "s", in)
	if err != nil {
		t.Fatal(err)
	}
	a := out.(*Analysis)
	if a.MeetsDepth || !a.Surface.Surface || len(a.Missing) == 0 || a.Skeptic != nil {
		t.Fatalf("analysis: %+v", a)
	}
	rin, _ := json.Marshal(Report{Symptom: "crash on save", Cause: "nil config", Mechanism: "config loaded lazily", Files: []string{"cfg/load.go"}, Tags: []string{"nil"}, Diff: diff})
	rec, err := record.Handle(context.Background(), h, "s", rin)
	if err != nil {
		t.Fatal(err)
	}
	if rec.(map[string]any)["fixKind"] != "symptom_patch" {
		t.Fatalf("rec: %+v", rec)
	}
	sout, _ := search.Handle(context.Background(), h, "s", json.RawMessage(`{"query":"crash save nil config"}`))
	if len(sout.([]Hit)) != 1 {
		t.Fatalf("search: %+v", sout)
	}
	if len(h.events) != 1 || h.events[0].Kind != model.EvExtension {
		t.Fatalf("events: %+v", h.events)
	}
	// second analyze now sees the similar defect.
	out, _ = analyze.Handle(context.Background(), h, "s", json.RawMessage(`{"symptom":"crash on save nil config","fix_summary":"x"}`))
	if len(out.(*Analysis).Similar) != 1 || out.(*Analysis).Recurrence == "" {
		t.Fatalf("similar: %+v", out)
	}
}

func TestSkepticUsesDifferentModel(t *testing.T) {
	e, h := newExt(t, "")
	h.sess = model.Session{ID: "s", Agent: model.AgentClaude, Model: "opus"}
	h.models = []extapi.AgentInfo{
		{ID: model.AgentClaude, Installed: true, LoggedIn: "yes", Models: []string{"opus", "sonnet"}},
		{ID: model.AgentCodex, Installed: true, LoggedIn: "no", Models: []string{"gpt-5"}},
		{ID: model.AgentGrok, Installed: true, LoggedIn: "yes", Models: []string{"grok-4"}},
	}
	h.complete = func(r extapi.CompleteRequest) (extapi.CompleteResponse, error) {
		return extapi.CompleteResponse{Text: "```json\n{\"verdict\":\"reject\",\"objections\":[\"does not explain the intermittent case\"],\"missing_evidence\":[\"log\"],\"upstream_design_issue\":\"\"}\n```"}, nil
	}
	a, err := e.Analyze(context.Background(), "s", Report{Symptom: "401", Cause: "no lock", FixSummary: "added lock"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Skeptic == nil || a.Skeptic.Verdict != "reject" || a.Skeptic.Model != "grok:grok-4" {
		t.Fatalf("skeptic: %+v", a.Skeptic)
	}
	if h.lastReq.Model == "claude:opus" || !h.lastReq.JSON || !h.lastReq.ReadOnly {
		t.Fatalf("req: %+v", h.lastReq)
	}
	if !strings.Contains(a.Next, "質疑") {
		t.Fatalf("next: %s", a.Next)
	}
	// only same-agent alternative available -> still a different model
	h.models = h.models[:1]
	a, _ = e.Analyze(context.Background(), "s", Report{Symptom: "401", Cause: "no lock"})
	if a.Skeptic.Model != "claude:sonnet" {
		t.Fatalf("fallback model: %+v", a.Skeptic)
	}
	// nothing else -> unavailable
	h.models = []extapi.AgentInfo{{ID: model.AgentClaude, Installed: true, LoggedIn: "yes", Models: []string{"opus"}}}
	a, _ = e.Analyze(context.Background(), "s", Report{Symptom: "401", Cause: "no lock"})
	if a.Skeptic.Verdict != "unavailable" {
		t.Fatalf("want unavailable: %+v", a.Skeptic)
	}
}

func TestStartCommandInjectsPrompt(t *testing.T) {
	e, h := newExt(t, "")
	if err := e.cmdStart(context.Background(), h, extapi.CommandContext{Session: "s"}); err != nil || len(h.sent) != 1 || !strings.Contains(h.sent[0], "rootcause_analyze") {
		t.Fatalf("err=%v sent=%v", err, h.sent)
	}
	if err := e.cmdStart(context.Background(), h, extapi.CommandContext{}); err == nil {
		t.Fatal("expected error without session")
	}
}

func TestManifestAndPanel(t *testing.T) {
	m := New().Manifest()
	if m.ID != ExtID || len(m.Contributes.MCPTools) != 4 || len(m.Contributes.Panels) != 1 || len(m.Contributes.Panels[0].Assets["index.html"]) == 0 {
		t.Fatalf("manifest: %+v", m)
	}
	if !json.Valid(m.Contributes.Settings) {
		t.Fatal("settings schema invalid")
	}
}

func TestSurfaceReminderOncePerTurn(t *testing.T) {
	e, h := newExt(t, "")
	ctx := context.Background()
	for i := 0; i < 6; i++ {
		ev := model.HookEvent{Name: "PostToolUse", Tool: "Edit", Raw: editRaw("a.js", "run()", fmt.Sprintf("try { run%d() } catch (e) {\n}", i))}
		e.OnHook(ctx, h, ev, "s-1")
	}
	e.OnHook(ctx, h, model.HookEvent{Name: "Stop"}, "s-1")
	if len(h.notices) != 1 {
		t.Fatalf("want 1 notice per turn, got %d", len(h.notices))
	}
	rs := e.visibleReminders()
	if len(rs) != 1 || !strings.Contains(rs[0].Text, "×6") {
		t.Fatalf("reminders: %+v", rs)
	}
	// next turn may remind again
	e.OnHook(ctx, h, model.HookEvent{Name: "UserPromptSubmit", Prompt: "next"}, "s-1")
	e.OnHook(ctx, h, model.HookEvent{Name: "PostToolUse", Tool: "Edit", Raw: editRaw("b.js", "go()", "try { go() } catch (e) {\n}")}, "s-1")
	if len(h.notices) != 2 {
		t.Fatalf("second turn: %d notices", len(h.notices))
	}
}

func TestPanelScopeFilter(t *testing.T) {
	e, _ := newExt(t, "")
	ds := []Defect{{ID: "d1", Project: "p1"}, {ID: "d2", Project: "p2"}}
	if got := e.filterDefects(scopeFilter{Project: "p1"}, ds); len(got) != 1 || got[0].ID != "d1" {
		t.Fatalf("project scope: %+v", got)
	}
	if got := e.filterDefects(scopeFilter{Project: "p1", Scope: "all"}, ds); len(got) != 2 {
		t.Fatalf("all scope: %+v", got)
	}
	rs := []Reminder{{ID: "r1", Project: "p2"}}
	if got := e.filterReminders(scopeFilter{Project: "p1"}, rs); len(got) != 0 {
		t.Fatalf("reminder leaked across projects: %+v", got)
	}
	if !underDir(`C:\Users\x\Proj\src\a.go`, `c:\users\x\proj`) && filepath.Separator == '\\' {
		t.Fatal("underDir")
	}
}

func TestRecurrenceNeedsRealOverlap(t *testing.T) {
	old := Defect{Symptom: "一般建築蓋瓜機:耕地耕好後、放水前就變回泥土,種子種不下去,機器人一直回頭重耕", Cause: "耕地旁沒有水源時會退化成泥土"}
	if similarSymptom("網頁GUI email驗證碼收信 機器人一直收不到信，幫我修", old) {
		t.Fatal("unrelated prompt matched an old defect")
	}
	if !similarSymptom("蓋瓜機時耕地放水前又變回泥土，種子種不下去", old) {
		t.Fatal("same symptom should match")
	}
}

func TestKBArchiveAndRemove(t *testing.T) {
	kb := OpenKB(t.TempDir())
	_ = kb.Add(Defect{ID: "d1", Symptom: "登出 token 失效"})
	_ = kb.Add(Defect{ID: "d2", Symptom: "登出 token 失效 again"})
	if _, ok, err := kb.Update("d1", func(d *Defect) { d.Archived = true }); !ok || err != nil {
		t.Fatal(ok, err)
	}
	for _, h := range kb.Search("登出 token", 5) {
		if h.Defect.ID == "d1" {
			t.Fatal("archived defect still searchable")
		}
	}
	if ok, err := kb.Remove("d2"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	re := OpenKB(filepath.Dir(kb.path)).All()
	if len(re) != 1 || re[0].ID != "d1" || !re[0].Archived {
		t.Fatalf("reloaded = %+v", re)
	}
}
