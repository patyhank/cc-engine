package council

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
	t        *testing.T
	script   *scn
	storage  string
	settings string
	project  model.Project

	mu        sync.Mutex
	posts     map[string]int
	lastPost  map[string]any
	artifacts []model.Artifact
	notices   []model.Notification
	sent      []string
	status    []string
}

func (h *fakeHost) Projects() extapi.ProjectsAPI   { return projAPI{h} }
func (h *fakeHost) Agents() extapi.AgentsAPI       { return agentsAPI{h} }
func (h *fakeHost) Sessions() extapi.SessionsAPI   { return sessionsAPI{h} }
func (h *fakeHost) Tasks() extapi.TasksAPI         { return nil }
func (h *fakeHost) Artifacts() extapi.ArtifactsAPI { return artsAPI{h} }
func (h *fakeHost) UI() extapi.UIAPI               { return uiAPI{h} }
func (h *fakeHost) Events() extapi.EventsAPI       { return nil }
func (h *fakeHost) Storage() string                { return h.storage }
func (h *fakeHost) Log() *slog.Logger              { return slog.New(slog.DiscardHandler) }
func (h *fakeHost) Settings(v any) error {
	if h.settings == "" {
		return nil
	}
	return json.Unmarshal([]byte(h.settings), v)
}

type projAPI struct{ h *fakeHost }

func (p projAPI) List() []model.Project { return []model.Project{p.h.project} }
func (p projAPI) Get(id model.ID) (model.Project, bool) {
	return p.h.project, id == p.h.project.ID
}

type agentsAPI struct{ h *fakeHost }

func (a agentsAPI) List(ctx context.Context) ([]extapi.AgentInfo, error) {
	return []extapi.AgentInfo{
		{ID: model.AgentClaude, Installed: true, LoggedIn: "yes"},
		{ID: model.AgentCodex, Installed: true, LoggedIn: "yes"},
		{ID: model.AgentGrok, Installed: false, LoggedIn: "unknown"},
	}, nil
}
func (a agentsAPI) Complete(ctx context.Context, req extapi.CompleteRequest) (extapi.CompleteResponse, error) {
	return a.h.script.Complete(ctx, req)
}

type sessionsAPI struct{ h *fakeHost }

func (s sessionsAPI) List() []model.Session { return nil }
func (s sessionsAPI) Get(id model.ID) (model.Session, bool) {
	return model.Session{ID: id, Project: s.h.project.ID}, id == "s-caller"
}
func (s sessionsAPI) Send(id model.ID, text string, queue bool) error {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	s.h.sent = append(s.h.sent, string(id)+": "+text)
	return nil
}
func (s sessionsAPI) Output(id model.ID, limit int) []model.OutputItem { return nil }

type artsAPI struct{ h *fakeHost }

func (p artsAPI) Create(ctx context.Context, a model.Artifact) (model.Artifact, error) {
	p.h.mu.Lock()
	defer p.h.mu.Unlock()
	a.ID = model.NewID("a")
	p.h.artifacts = append(p.h.artifacts, a)
	return a, nil
}
func (p artsAPI) Update(ctx context.Context, id model.ID, v model.ArtifactVersion) (model.Artifact, error) {
	return model.Artifact{}, nil
}
func (p artsAPI) Get(id model.ID) (model.Artifact, bool) { return model.Artifact{}, false }

type uiAPI struct{ h *fakeHost }

func (u uiAPI) Notify(n model.Notification) {
	u.h.mu.Lock()
	u.h.notices = append(u.h.notices, n)
	u.h.mu.Unlock()
}
func (u uiAPI) SetStatus(itemID, text string) {
	u.h.mu.Lock()
	u.h.status = append(u.h.status, text)
	u.h.mu.Unlock()
}
func (u uiAPI) Decorate(session model.ID, item model.OutputItem) {}
func (u uiAPI) Post(viewID string, msg any) error {
	u.h.mu.Lock()
	defer u.h.mu.Unlock()
	u.h.posts[viewID]++
	if m, ok := msg.(map[string]any); ok && m["type"] == "snapshot" {
		u.h.lastPost = m
	}
	return nil
}
func (u uiAPI) Confirm(ctx context.Context, title, body string) (bool, error) { return true, nil }

func newHost(t *testing.T, s *scn) (*fakeHost, extapi.Host, string) {
	dir := t.TempDir()
	t.Setenv("CCE_HOME", dir)
	api := filepath.Join(dir, "api")
	web := filepath.Join(dir, "web")
	_ = os.MkdirAll(api, 0o755)
	_ = os.MkdirAll(web, 0o755)
	_ = os.WriteFile(filepath.Join(web, "spec.md"), []byte("GROUND-TRUTH-IN-SECOND-FOLDER"), 0o644)
	h := &fakeHost{t: t, script: s, storage: filepath.Join(dir, "store"), posts: map[string]int{},
		project: model.Project{ID: "p-1", Name: "two repos", Folders: []model.Folder{{Path: api, Name: "api", IsGit: true}, {Path: web, Name: "web", IsGit: true}}}}
	return h, h, dir
}

func callTool(t *testing.T, x *Ext, h extapi.Host, name string, in any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(in)
	for _, tl := range x.Manifest().Contributes.MCPTools {
		if tl.Name == name {
			out, err := tl.Handle(context.Background(), h, "s-caller", b)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			raw, _ := json.Marshal(out)
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			return m
		}
	}
	t.Fatalf("no tool %s", name)
	return nil
}

func TestManifestContributions(t *testing.T) {
	m := New().Manifest()
	if m.ID != "ext.council" || !m.Builtin {
		t.Fatalf("manifest %+v", m)
	}
	cmds := map[string]bool{}
	for _, c := range m.Contributes.Commands {
		cmds[c.ID] = c.Run != nil
	}
	if !cmds["council.start"] || !cmds["council.open"] {
		t.Fatalf("commands %v", cmds)
	}
	tools := map[string]json.RawMessage{}
	for _, tl := range m.Contributes.MCPTools {
		tools[tl.Name] = tl.InputSchema
		if tl.Handle == nil || !json.Valid(tl.InputSchema) || tl.Description == "" {
			t.Errorf("tool %s incomplete", tl.Name)
		}
	}
	for _, n := range []string{"council_start", "council_status", "council_result"} {
		if _, ok := tools[n]; !ok {
			t.Errorf("missing tool %s", n)
		}
	}
	var sch struct {
		Required   []string       `json:"required"`
		Properties map[string]any `json:"properties"`
	}
	_ = json.Unmarshal(tools["council_start"], &sch)
	for _, p := range []string{"problem", "context", "files", "models", "max_rounds", "focus"} {
		if _, ok := sch.Properties[p]; !ok {
			t.Errorf("council_start lacks %q", p)
		}
	}
	if len(sch.Required) != 1 || sch.Required[0] != "problem" {
		t.Errorf("required %v", sch.Required)
	}
	if len(m.Contributes.Panels) != 1 || len(m.Contributes.Tabs) != 1 || len(m.Contributes.ArtifactKinds) != 1 {
		t.Fatalf("views: %+v", m.Contributes)
	}
	if m.Contributes.ArtifactKinds[0].Kind != "council" {
		t.Fatal("artifact kind must be council")
	}
	if !json.Valid(m.Contributes.Settings) {
		t.Fatal("settings schema invalid")
	}
	for _, v := range []struct {
		name   string
		assets map[string][]byte
		entry  string
		must   []string
	}{
		{"board", m.Contributes.Panels[0].Assets, m.Contributes.Panels[0].Entry, []string{"Issue 看板", "收斂", "席次", "主席草案", "#60CDFF", "cce.ext"}},
		{"hall", m.Contributes.Tabs[0].Assets, m.Contributes.Tabs[0].Entry, []string{"議會議場", "誰挑戰了誰", "#60CDFF", "cce.ext"}},
		{"artifact", m.Contributes.ArtifactKinds[0].Assets, m.Contributes.ArtifactKinds[0].Entry, []string{"council.json"}},
	} {
		page := string(v.assets[v.entry])
		if page == "" {
			t.Fatalf("%s: empty entry", v.name)
		}
		if strings.Contains(page, "{{CSS}}") || strings.Contains(page, "{{JS}}") {
			t.Errorf("%s: placeholders not inlined", v.name)
		}
		for _, s := range v.must {
			if !strings.Contains(page, s) {
				t.Errorf("%s page lacks %q", v.name, s)
			}
		}
	}
}

func waitFinished(t *testing.T, x *Ext, h extapi.Host, id string) map[string]any {
	t.Helper()
	res := callTool(t, x, h, "council_result", map[string]any{"id": id, "wait_seconds": 15})
	if res["finished"] != true {
		t.Fatalf("council did not finish: %v", res)
	}
	return res
}

func TestStartToolRunsPersistsAndCreatesArtifact(t *testing.T) {
	s := &scn{
		planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1)),
		issues: func(r int, seat string) []map[string]any {
			if r == 1 {
				return []map[string]any{major("x " + seat)}
			}
			return nil
		},
		standing: func(r int, seat string, listed []string) []string {
			if r == 1 {
				return listed
			}
			return nil
		},
		tokens: 50,
	}
	fh, h, _ := newHost(t, s)
	fh.settings = `{"rounds":3,"seatModels":["claude:sonnet","codex:","grok:"]}`
	x := New()
	if err := x.Activate(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	defer x.Deactivate()

	start := callTool(t, x, h, "council_start", map[string]any{"problem": "Is the tutorial OK?", "context": "ctx", "files": []string{"spec.md"}, "max_rounds": 3})
	id, _ := start["id"].(string)
	if id == "" {
		t.Fatalf("start result %v", start)
	}
	res := waitFinished(t, x, h, id)
	if res["outcome"] != OutcomeConverged || !strings.Contains(res["markdown"].(string), "final r2") {
		t.Fatalf("result %v", res)
	}
	// persisted files
	dir := filepath.Join(fh.storage, id)
	for _, f := range []string{"state.json", "transcript.jsonl", "final.md"} {
		if b, err := os.ReadFile(filepath.Join(dir, f)); err != nil || len(b) == 0 {
			t.Errorf("%s missing: %v", f, err)
		}
	}
	tb, _ := os.ReadFile(filepath.Join(dir, "transcript.jsonl"))
	lines := strings.Split(strings.TrimSpace(string(tb)), "\n")
	kinds := map[string]bool{}
	for _, l := range lines {
		var ev Event
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatalf("bad transcript line %q", l)
		}
		kinds[ev.Kind] = true
	}
	for _, k := range []string{"seats", "round.start", "statement", "draft", "vote", "round.end", "done"} {
		if !kinds[k] {
			t.Errorf("transcript lacks %s events (%v)", k, kinds)
		}
	}
	// artifact
	fh.mu.Lock()
	defer fh.mu.Unlock()
	if len(fh.artifacts) != 1 {
		t.Fatalf("artifacts %d", len(fh.artifacts))
	}
	a := fh.artifacts[0]
	if a.Kind != "council" || a.Project != "p-1" || a.Session != "s-caller" || len(a.Versions) != 1 {
		t.Fatalf("artifact %+v", a)
	}
	var st State
	if err := json.Unmarshal(a.Versions[0].Files["council.json"], &st); err != nil || st.ID != id || len(st.Rounds) != 2 {
		t.Fatalf("council.json: %v %+v", err, st.ID)
	}
	if !strings.Contains(string(a.Versions[0].Files["index"]), "議會報告") {
		t.Fatal("artifact markdown missing")
	}
	if res["artifact"] != string(a.ID) {
		t.Fatalf("result artifact %v vs %v", res["artifact"], a.ID)
	}
	// views were fed
	if fh.posts[ViewBoard] == 0 || fh.posts[ViewHall] == 0 || fh.lastPost == nil || len(fh.notices) == 0 {
		t.Fatalf("UI not fed: posts=%v notices=%d", fh.posts, len(fh.notices))
	}
	// multi-folder project: relative grounding found in the second folder; both folders told to seats
	op := s.requests("opening")[0].Prompt
	if !strings.Contains(op, "GROUND-TRUTH-IN-SECOND-FOLDER") || !strings.Contains(op, filepath.Join("api")) || !strings.Contains(op, "web") {
		t.Fatalf("opening prompt lacks grounding or folders:\n%s", op)
	}
	// the unusable agent (grok not installed) is filtered from the default mix
	for _, st := range s.requests("opening") {
		if strings.HasPrefix(string(st.Model), "grok") {
			t.Fatal("seat assigned to an uninstalled agent")
		}
	}
}

func TestStatusToolAndRestartPersistence(t *testing.T) {
	s := &scn{planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1), mkSeat("late", 2, "brand"))}
	fh, h, _ := newHost(t, s)
	x := New()
	_ = x.Activate(context.Background(), h)
	id := callTool(t, x, h, "council_start", map[string]any{"problem": "p", "max_rounds": 2})["id"].(string)
	waitFinished(t, x, h, id)
	st := callTool(t, x, h, "council_status", map[string]any{"id": id})
	sum := st["summary"].(map[string]any)
	if sum["status"] != StatusDone || len(st["seats"].([]any)) != 3 {
		t.Fatalf("status %v", st)
	}
	all := callTool(t, x, h, "council_status", map[string]any{})
	if len(all["councils"].([]any)) != 1 {
		t.Fatalf("list %v", all)
	}
	_ = x.Deactivate()

	// a new extension instance reloads it from storage
	x2 := New()
	if err := x2.Activate(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	got, err := x2.HandleUI(context.Background(), h, "get", json.RawMessage(`{"id":"`+id+`"}`))
	if err != nil || got.(State).ID != id {
		t.Fatalf("reload: %v %v", err, got)
	}
	// an unfinished state on disk becomes "stopped"
	dir := filepath.Join(fh.storage, "c-unfinished")
	_ = os.MkdirAll(dir, 0o755)
	b, _ := json.Marshal(State{ID: "c-unfinished", Title: "u", Status: StatusRunning, Created: time.Now()})
	_ = os.WriteFile(filepath.Join(dir, "state.json"), b, 0o644)
	x3 := New()
	_ = x3.Activate(context.Background(), h)
	r, _ := x3.get("c-unfinished")
	if r.snapshot().Status != StatusStopped {
		t.Fatalf("unfinished council status %q", r.snapshot().Status)
	}
}

func TestStartValidation(t *testing.T) {
	s := &scn{}
	_, h, _ := newHost(t, s)
	x := New()
	_ = x.Activate(context.Background(), h)
	defer x.Deactivate()
	if _, err := x.start(h, "", StartArgs{}); err == nil {
		t.Fatal("empty problem must fail")
	}
	if _, err := x.start(h, "", StartArgs{Problem: "p", Models: []model.ModelRef{"nonsense"}}); err == nil {
		t.Fatal("bad model ref must fail")
	}
	if _, err := x.start(h, "", StartArgs{Problem: "p", Models: []model.ModelRef{"claude:opus", "codex:gpt-5"}, MaxRounds: 1}); err != nil {
		t.Fatalf("valid refs rejected: %v", err)
	}
}

func TestPageAPIAndFailureNotification(t *testing.T) {
	s := &scn{planner: "garbage, never JSON"}
	fh, h, _ := newHost(t, s)
	x := New()
	_ = x.Activate(context.Background(), h)
	defer x.Deactivate()
	ctx := context.Background()
	out, err := x.HandleUI(ctx, h, "start", json.RawMessage(`{"problem":"from the page","maxRounds":1}`))
	if err != nil {
		t.Fatal(err)
	}
	id := out.(map[string]string)["id"]
	res := waitFinished(t, x, h, id)
	if res["error"] == "" || res["outcome"] != OutcomeFailed {
		t.Fatalf("a planner that never returns JSON must fail the council: %v", res)
	}
	fh.mu.Lock()
	lvl := fh.notices[len(fh.notices)-1].Level
	fh.mu.Unlock()
	if lvl != "error" {
		t.Fatalf("notice level %q", lvl)
	}
	list, _ := x.HandleUI(ctx, h, "list", nil)
	if len(list.([]Summary)) != 1 {
		t.Fatal("list")
	}
	if _, err := x.HandleUI(ctx, h, "nope", nil); err == nil {
		t.Fatal("unknown method must error")
	}
	if _, err := x.HandleUI(ctx, h, "stop", json.RawMessage(`{"id":"`+id+`"}`)); err != nil {
		t.Fatalf("stop on a finished council should not fail: %v", err)
	}
	// send needs a caller session
	if _, err := x.HandleUI(ctx, h, "send", json.RawMessage(`{"id":"`+id+`"}`)); err == nil {
		t.Fatal("send without caller must fail")
	}
}

func TestCommandsOpenAndStart(t *testing.T) {
	s := &scn{planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1))}
	fh, h, _ := newHost(t, s)
	x := New()
	_ = x.Activate(context.Background(), h)
	defer x.Deactivate()
	run := func(id string, c extapi.CommandContext) {
		for _, cmd := range x.Manifest().Contributes.Commands {
			if cmd.ID == id {
				if err := cmd.Run(context.Background(), h, c); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		t.Fatalf("no command %s", id)
	}
	run("council.start", extapi.CommandContext{}) // nothing selected: warns, opens
	fh.mu.Lock()
	if len(fh.notices) != 1 || fh.notices[0].Level != "warn" {
		t.Fatalf("notices %+v", fh.notices)
	}
	fh.mu.Unlock()
	run("council.start", extapi.CommandContext{Session: "s-caller", Selection: "review this paragraph"})
	list := x.list()
	if len(list) != 1 {
		t.Fatalf("list %d", len(list))
	}
	waitFinished(t, x, h, list[0].ID)
	run("council.open", extapi.CommandContext{})
	fh.mu.Lock()
	defer fh.mu.Unlock()
	if fh.posts[ViewBoard] == 0 {
		t.Fatal("open must post to the board")
	}
}

func TestSendBackToSession(t *testing.T) {
	s := &scn{planner: seatsJSON(mkSeat("alpha", 1), mkSeat("beta", 1))}
	fh, h, _ := newHost(t, s)
	x := New()
	_ = x.Activate(context.Background(), h)
	defer x.Deactivate()
	id := callTool(t, x, h, "council_start", map[string]any{"problem": "p", "max_rounds": 1})["id"].(string)
	waitFinished(t, x, h, id)
	if _, err := x.HandleUI(context.Background(), h, "send", json.RawMessage(`{"id":"`+id+`"}`)); err != nil {
		t.Fatal(err)
	}
	fh.mu.Lock()
	defer fh.mu.Unlock()
	if len(fh.sent) != 1 || !strings.HasPrefix(fh.sent[0], "s-caller: 議會定稿") {
		t.Fatalf("sent %v", fh.sent)
	}
	exp, _ := x.HandleUI(context.Background(), h, "export", json.RawMessage(`{"id":"`+id+`"}`))
	if !strings.Contains(exp.(map[string]string)["markdown"], "議會報告") {
		t.Fatal("export")
	}
}
