package tasks

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

var update = flag.Bool("update", false, "update golden files")

// ---------------------------------------------------------------- fakes

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fakeBus struct {
	mu sync.Mutex
	ev []model.Event
}

func (b *fakeBus) Publish(ev model.Event) { b.mu.Lock(); b.ev = append(b.ev, ev); b.mu.Unlock() }
func (b *fakeBus) Subscribe(...model.EventKind) (<-chan model.Event, func()) {
	return make(chan model.Event), func() {}
}
func (b *fakeBus) events() []model.Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.Event(nil), b.ev...)
}
func (b *fakeBus) count() int { b.mu.Lock(); defer b.mu.Unlock(); return len(b.ev) }

type fakeProjects struct{ p model.Project }

func (f fakeProjects) List() []model.Project { return []model.Project{f.p} }
func (f fakeProjects) Get(id model.ID) (model.Project, bool) {
	return f.p, id == f.p.ID
}
func (f fakeProjects) Create(string, ...string) (model.Project, error) { return f.p, nil }
func (f fakeProjects) AddFolder(model.ID, string) (model.Project, error) {
	return f.p, nil
}
func (f fakeProjects) RemoveFolder(model.ID, string) (model.Project, error) {
	return f.p, nil
}
func (f fakeProjects) Rename(model.ID, string) (model.Project, error) { return f.p, nil }
func (f fakeProjects) Delete(model.ID) error                          { return nil }
func (f fakeProjects) ForPath(string) (model.Project, bool)           { return f.p, true }

type sent struct {
	id    model.ID
	text  string
	queue bool
}

type fakeSessions struct {
	mu       sync.Mutex
	sessions map[model.ID]model.Session
	opened   []core.OpenRequest
	sends    []sent
	openErr  error
}

func (f *fakeSessions) List() []model.Session { return nil }
func (f *fakeSessions) Get(id model.ID) (model.Session, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	return s, ok
}
func (f *fakeSessions) Send(id model.ID, text string, queue bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends = append(f.sends, sent{id, text, queue})
	return nil
}
func (f *fakeSessions) Output(model.ID, int) []model.OutputItem { return nil }
func (f *fakeSessions) Open(_ context.Context, r core.OpenRequest) (model.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.openErr != nil {
		return model.Session{}, f.openErr
	}
	f.opened = append(f.opened, r)
	s := model.Session{ID: model.NewID("s"), Task: r.Task, Dir: r.Dir, Project: r.Project, Folder: r.Folder, Agent: r.Agent}
	f.sessions[s.ID] = s
	return s, nil
}
func (f *fakeSessions) SetState(model.ID, model.SessionState) {}

type fakeAgents struct {
	mu    sync.Mutex
	plans []core.LaunchRequest
}

func (f *fakeAgents) List(context.Context) ([]extapi.AgentInfo, error) { return nil, nil }
func (f *fakeAgents) Complete(context.Context, extapi.CompleteRequest) (extapi.CompleteResponse, error) {
	return extapi.CompleteResponse{}, nil
}
func (f *fakeAgents) Launch(_ context.Context, r core.LaunchRequest) (core.LaunchPlan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plans = append(f.plans, r)
	return core.LaunchPlan{Argv: []string{"fake"}, Dir: r.Dir}, nil
}
func (f *fakeAgents) Models(context.Context, model.AgentID) ([]string, error) { return nil, nil }
func (f *fakeAgents) LoginArgv(model.AgentID) []string                        { return nil }
func (f *fakeAgents) reqs() []core.LaunchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]core.LaunchRequest(nil), f.plans...)
}

type fakeWT struct {
	mu   sync.Mutex
	made []core.WorktreeCreate
	err  error
}

func (f *fakeWT) Create(_ context.Context, o core.WorktreeCreate) (core.WorktreeInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return core.WorktreeInfo{}, f.err
	}
	f.made = append(f.made, o)
	return core.WorktreeInfo{Repo: o.Repo, Name: "fix-it", Branch: "fix/it", Path: filepath.Join(o.Repo, "wt")}, nil
}
func (f *fakeWT) List(context.Context, string) ([]core.WorktreeInfo, error) { return nil, nil }
func (f *fakeWT) Status(_ context.Context, w core.WorktreeInfo) (core.WorktreeInfo, error) {
	return w, nil
}
func (f *fakeWT) Diff(context.Context, core.WorktreeInfo) (string, error) { return "", nil }
func (f *fakeWT) Precheck(context.Context, core.WorktreeInfo) ([]string, error) {
	return nil, nil
}
func (f *fakeWT) Land(context.Context, core.WorktreeInfo, core.LandOptions) error { return nil }
func (f *fakeWT) Remove(context.Context, core.WorktreeInfo, bool) error           { return nil }

type fakeProc struct {
	done   chan Result
	killed chan struct{}
	once   sync.Once
	ref    string
}

func (p *fakeProc) Wait() Result { return <-p.done }
func (p *fakeProc) Kill() error {
	p.once.Do(func() { close(p.killed) })
	p.done <- Result{AgentRef: p.ref, Err: errors.New("killed")}
	return nil
}
func (p *fakeProc) finish(text string) { p.done <- Result{Text: text, AgentRef: p.ref} }

type fakeRunner struct {
	mu    sync.Mutex
	procs []*fakeProc
	next  chan struct{}
}

func (r *fakeRunner) Start(_ context.Context, _ core.LaunchPlan, on func(Update)) (Process, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := &fakeProc{done: make(chan Result, 2), killed: make(chan struct{}), ref: "agent-sess-1"}
	r.procs = append(r.procs, p)
	if on != nil {
		on(Update{AgentRef: p.ref})
	}
	return p, nil
}
func (r *fakeRunner) proc(t *testing.T, i int) *fakeProc {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		if len(r.procs) > i {
			p := r.procs[i]
			r.mu.Unlock()
			return p
		}
		r.mu.Unlock()
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("process %d never started", i)
	return nil
}

type env struct {
	e   *Engine
	clk *fakeClock
	bus *fakeBus
	ses *fakeSessions
	ag  *fakeAgents
	wt  *fakeWT
	run *fakeRunner
	dir string
}

const (
	pid     = model.ID("p-1")
	pathA   = "/repo/a"
	pathB   = "/repo/b"
	rootSes = model.ID("s-root")
)

func newEnv(t *testing.T, cfg Config) *env {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CCE_HOME", dir)
	v := &env{
		clk: &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}, bus: &fakeBus{},
		ses: &fakeSessions{sessions: map[model.ID]model.Session{}}, ag: &fakeAgents{}, wt: &fakeWT{}, run: &fakeRunner{},
		dir: filepath.Join(dir, "tasks"),
	}
	v.ses.sessions[rootSes] = model.Session{ID: rootSes, Agent: model.AgentCodex, Project: pid, Folder: pathB}
	v.open(t, cfg)
	return v
}

func (v *env) open(t *testing.T, cfg Config) {
	t.Helper()
	if cfg.Tick == 0 {
		cfg.Tick = 2 * time.Millisecond
	}
	proj := model.Project{ID: pid, Name: "P", Folders: []model.Folder{{Path: pathA, IsGit: true}, {Path: pathB, IsGit: true}}}
	e, err := New(Deps{Agents: v.ag, Worktrees: v.wt, Sessions: v.ses, Projects: fakeProjects{proj}, Bus: v.bus,
		Clock: v.clk.Now, Runner: v.run, Dir: v.dir, RelayExe: "cc-engine.exe", Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	v.e = e
}

func prop(mode model.TaskMode) extapi.Proposal {
	return extapi.Proposal{Title: "Fix logout", Goal: "Fix the race", Mode: mode, AutoSendS: -1,
		Handoff: model.HandoffPacket{Summary: "s"}}
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func state(v *env, id model.ID) model.TaskState {
	t, _ := v.e.Get(id)
	return t.State
}

// ---------------------------------------------------------------- tests

func TestProposeDefaultsFromSession(t *testing.T) {
	v := newEnv(t, Config{})
	task, err := v.e.Propose(context.Background(), rootSes, prop(""))
	if err != nil {
		t.Fatal(err)
	}
	if task.Project != pid || task.Folder != pathB || task.Agent != model.AgentCodex || task.Mode != model.ModeInteractive {
		t.Fatalf("defaults wrong: %+v", task)
	}
	if task.State != model.TaskProposed || task.Depth != 1 || task.ProposedBy != rootSes {
		t.Fatalf("state: %+v", task)
	}
	if v.bus.count() == 0 {
		t.Fatal("no EvTask published")
	}
	p := prop("")
	p.Folder = pathA
	task, err = v.e.Propose(context.Background(), rootSes, p)
	if err != nil || task.Folder != pathA {
		t.Fatalf("explicit folder: %v %+v", err, task)
	}
}

func TestProposeValidation(t *testing.T) {
	v := newEnv(t, Config{})
	ctx := context.Background()
	bad := []extapi.Proposal{
		{Title: "x"},                                // no goal
		{Goal: "g", Mode: "weird"},                  // bad mode
		{Goal: "g", Agent: "nope"},                  // bad agent
		{Goal: "g", Project: "p-404"},               // unknown project
		{Goal: "g", Folder: "/elsewhere"},           // folder not in project
		{Goal: "g", Project: pid, Folder: "/other"}, // same
	}
	for i, p := range bad {
		if _, err := v.e.Propose(ctx, rootSes, p); err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
	if _, err := v.e.Propose(ctx, "s-unknown", extapi.Proposal{Goal: "g"}); err == nil {
		t.Error("unknown session without project must fail")
	}
	// title derived from goal
	task, err := v.e.Propose(ctx, rootSes, extapi.Proposal{Goal: "do the thing\nmore", AutoSendS: -1})
	if err != nil || task.Title != "do the thing" {
		t.Fatalf("title: %v %q", err, task.Title)
	}
}

func TestDepthLimit(t *testing.T) {
	v := newEnv(t, Config{MaxDepth: 2})
	ctx := context.Background()
	from := rootSes
	for depth := 1; depth <= 2; depth++ {
		task, err := v.e.Propose(ctx, from, prop(model.ModeInteractive))
		if err != nil {
			t.Fatalf("depth %d: %v", depth, err)
		}
		if task.Depth != depth {
			t.Fatalf("depth = %d want %d", task.Depth, depth)
		}
		task, err = v.e.Confirm(ctx, task.ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		from = task.Session
	}
	if _, err := v.e.Propose(ctx, from, prop(model.ModeInteractive)); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("want depth error, got %v", err)
	}
	child := v.e.List()[1]
	if child.Parent != v.e.List()[0].ID {
		t.Fatalf("parent link: %+v", child)
	}
}

func TestCountdownFires(t *testing.T) {
	v := newEnv(t, Config{})
	p := prop(model.ModeInteractive)
	p.AutoSendS = 8
	task, _ := v.e.Propose(context.Background(), rootSes, p)
	rem, held, ok := v.e.Countdown(task.ID)
	if !ok || held || rem != 8*time.Second {
		t.Fatalf("countdown: %v %v %v", rem, held, ok)
	}
	v.clk.Add(7 * time.Second)
	time.Sleep(30 * time.Millisecond)
	if state(v, task.ID) != model.TaskProposed {
		t.Fatal("fired early")
	}
	v.clk.Add(2 * time.Second)
	eventually(t, "auto start", func() bool { return state(v, task.ID) == model.TaskRunning })
	if len(v.ses.opened) != 1 {
		t.Fatalf("opened %d sessions", len(v.ses.opened))
	}
}

func TestDefaultAutoSendAndWait(t *testing.T) {
	v := newEnv(t, Config{DefaultAutoSendS: 5})
	p := prop("")
	p.AutoSendS = 0 // use config default
	a, _ := v.e.Propose(context.Background(), rootSes, p)
	p.AutoSendS = -1 // wait for the user
	b, _ := v.e.Propose(context.Background(), rootSes, p)
	if rem, _, ok := v.e.Countdown(a.ID); !ok || rem != 5*time.Second {
		t.Fatalf("default countdown: %v %v", rem, ok)
	}
	if _, _, ok := v.e.Countdown(b.ID); ok {
		t.Fatal("waiting task should have no countdown")
	}
	v.clk.Add(time.Hour)
	time.Sleep(30 * time.Millisecond)
	if state(v, b.ID) != model.TaskProposed {
		t.Fatal("wait-for-user task started on its own")
	}
}

func TestHoldAndRelease(t *testing.T) {
	v := newEnv(t, Config{})
	p := prop(model.ModeInteractive)
	p.AutoSendS = 8
	task, _ := v.e.Propose(context.Background(), rootSes, p)
	v.clk.Add(3 * time.Second)
	if err := v.e.Hold(task.ID); err != nil {
		t.Fatal(err)
	}
	v.clk.Add(time.Hour) // the user is editing
	time.Sleep(30 * time.Millisecond)
	if state(v, task.ID) != model.TaskProposed {
		t.Fatal("held task started")
	}
	rem, held, _ := v.e.Countdown(task.ID)
	if !held || rem != 5*time.Second {
		t.Fatalf("held remaining = %v held=%v", rem, held)
	}
	if err := v.e.Release(task.ID); err != nil {
		t.Fatal(err)
	}
	v.clk.Add(4 * time.Second)
	time.Sleep(30 * time.Millisecond)
	if state(v, task.ID) != model.TaskProposed {
		t.Fatal("fired before remaining elapsed")
	}
	v.clk.Add(2 * time.Second)
	eventually(t, "start after release", func() bool { return state(v, task.ID) == model.TaskRunning })
}

func TestConfirmWithEdits(t *testing.T) {
	v := newEnv(t, Config{})
	task, _ := v.e.Propose(context.Background(), rootSes, prop(model.ModeInteractive))
	out, err := v.e.Confirm(context.Background(), task.ID, &extapi.Proposal{
		Agent: model.AgentGrok, Model: "grok-4", Mode: model.ModeInteractive, Isolate: true, Folder: pathA,
		Handoff: model.HandoffPacket{Notes: "mind the lock", Images: []string{"/a/b.png"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != model.TaskRunning || out.Agent != model.AgentGrok || out.Model != "grok-4" || out.Folder != pathA {
		t.Fatalf("edit not applied: %+v", out)
	}
	if len(v.wt.made) != 1 || v.wt.made[0].Repo != pathA || v.wt.made[0].Title != "Fix logout" {
		t.Fatalf("worktree: %+v", v.wt.made)
	}
	if out.Worktree != "fix-it" || out.Dir != filepath.Join(pathA, "wt") {
		t.Fatalf("worktree not recorded: %+v", out)
	}
	o := v.ses.opened[0]
	if o.Agent != model.AgentGrok || o.Dir != out.Dir || o.Branch != "fix/it" || o.Task != out.ID || o.Worktree != "fix-it" {
		t.Fatalf("open request: %+v", o)
	}
	if !strings.Contains(o.Prompt, "mind the lock") || !strings.Contains(o.Prompt, "/a/b.png") || len(o.Images) != 1 {
		t.Fatalf("prompt missing edits: %s", o.Prompt)
	}
	if out.Session == "" {
		t.Fatal("session not recorded")
	}
	if _, err := v.e.Confirm(context.Background(), task.ID, nil); err == nil {
		t.Fatal("double confirm must fail")
	}
}

func TestConfirmFailureMarksFailed(t *testing.T) {
	v := newEnv(t, Config{})
	v.wt.err = errors.New("not a git repo")
	task, _ := v.e.Propose(context.Background(), rootSes, prop(model.ModeInteractive))
	out, err := v.e.Confirm(context.Background(), task.ID, &extapi.Proposal{Isolate: true})
	if err == nil || out.State != model.TaskFailed || !strings.Contains(out.Result, "not a git repo") {
		t.Fatalf("got %v %+v", err, out)
	}
	if got, err := v.e.Wait(context.Background(), task.ID); err != nil || got.State != model.TaskFailed {
		t.Fatalf("wait: %v %+v", err, got)
	}
}

func TestCancelProposed(t *testing.T) {
	v := newEnv(t, Config{})
	p := prop("")
	p.AutoSendS = 1
	task, _ := v.e.Propose(context.Background(), rootSes, p)
	if err := v.e.Cancel(task.ID); err != nil {
		t.Fatal(err)
	}
	v.clk.Add(time.Minute)
	time.Sleep(30 * time.Millisecond)
	if state(v, task.ID) != model.TaskCancelled || len(v.ses.opened) != 0 {
		t.Fatal("cancelled task started")
	}
	if err := v.e.Cancel(task.ID); err == nil {
		t.Fatal("cancel of terminal task must fail")
	}
	if err := v.e.Supplement(task.ID, model.Supplement{Text: "x"}); err == nil {
		t.Fatal("supplement to cancelled must fail")
	}
}

func TestInteractiveSupplement(t *testing.T) {
	v := newEnv(t, Config{})
	task, _ := v.e.Propose(context.Background(), rootSes, prop(model.ModeInteractive))
	task, _ = v.e.Confirm(context.Background(), task.ID, nil)
	if err := v.e.Supplement(task.ID, model.Supplement{Text: "also check X", Images: []string{"/i.png"}}); err != nil {
		t.Fatal(err)
	}
	if err := v.e.Supplement(task.ID, model.Supplement{Text: "STOP, do Y", Interrupt: true}); err != nil {
		t.Fatal(err)
	}
	if len(v.ses.sends) != 2 {
		t.Fatalf("sends: %+v", v.ses.sends)
	}
	s0, s1 := v.ses.sends[0], v.ses.sends[1]
	if s0.id != task.Session || !s0.queue || !strings.Contains(s0.text, "[image: /i.png]") {
		t.Fatalf("first: %+v", s0)
	}
	if s1.queue || s1.text != "STOP, do Y" {
		t.Fatalf("second: %+v", s1)
	}
	got, _ := v.e.Get(task.ID)
	if len(got.Supplements) != 2 || !got.Supplements[0].Sent || !got.Supplements[1].Sent {
		t.Fatalf("sent flags: %+v", got.Supplements)
	}
}

func TestSupplementBeforeStartIsInHandoff(t *testing.T) {
	v := newEnv(t, Config{})
	task, _ := v.e.Propose(context.Background(), rootSes, prop(model.ModeInteractive))
	if err := v.e.Supplement(task.ID, model.Supplement{Text: "extra detail"}); err != nil {
		t.Fatal(err)
	}
	out, _ := v.e.Confirm(context.Background(), task.ID, nil)
	if !strings.Contains(v.ses.opened[0].Prompt, "extra detail") || !out.Supplements[0].Sent {
		t.Fatalf("supplement lost: %+v", out.Supplements)
	}
}

func TestHeadlessRunAndResult(t *testing.T) {
	v := newEnv(t, Config{})
	p := prop(model.ModeHeadless)
	p.Agent = model.AgentClaude
	task, _ := v.e.Propose(context.Background(), rootSes, p)
	out, err := v.e.Confirm(context.Background(), task.ID, nil)
	if err != nil || out.State != model.TaskRunning {
		t.Fatalf("%v %+v", err, out)
	}
	req := v.ag.reqs()[0]
	if req.Interactive || req.Resume != "" || req.Agent != model.AgentClaude || req.Dir != pathB ||
		len(req.ExtraDirs) != 1 || req.ExtraDirs[0] != pathA || req.RelayExe != "cc-engine.exe" {
		t.Fatalf("launch request: %+v", req)
	}
	if !strings.Contains(req.Prompt, "Fix the race") || !strings.Contains(req.Prompt, "final message") {
		t.Fatalf("prompt: %s", req.Prompt)
	}
	pr := v.run.proc(t, 0)
	go pr.finish("all fixed")
	got, err := v.e.Wait(context.Background(), task.ID)
	if err != nil || got.State != model.TaskDone || got.Result != "all fixed" {
		t.Fatalf("wait: %v %+v", err, got)
	}
	if v.e.AgentRef(task.ID) != "agent-sess-1" {
		t.Fatalf("agent ref %q", v.e.AgentRef(task.ID))
	}
}

type permProc struct {
	fakeProc
	got chan string
}

func (p *permProc) Respond(req, opt string) error { p.got <- req + ":" + opt; return nil }

func TestHeadlessPermissionBlocksAndResponds(t *testing.T) {
	v := newEnv(t, Config{})
	pp := &permProc{fakeProc: fakeProc{done: make(chan Result, 2), killed: make(chan struct{}), ref: "r"}, got: make(chan string, 1)}
	var upd func(Update)
	v.e.d.Runner = runnerFunc(func(on func(Update)) Process { upd = on; return pp })
	p := prop(model.ModeHeadless)
	p.Agent = model.AgentClaude
	task, _ := v.e.Propose(context.Background(), rootSes, p)
	if _, err := v.e.Confirm(context.Background(), task.ID, nil); err != nil {
		t.Fatal(err)
	}
	upd(Update{Permission: &model.PermissionRequest{ID: "p-1", Title: "rm -rf build", Options: []model.PermissionOption{{OptionID: "allow", Name: "Allow once", Kind: "allow_once"}}}})
	got, _ := v.e.Get(task.ID)
	if got.State != model.TaskBlocked || len(got.Permissions) != 1 {
		t.Fatalf("%+v", got)
	}
	if err := v.e.Respond(task.ID, "nope", "allow"); err == nil {
		t.Fatal("unknown request must fail")
	}
	if err := v.e.Respond(task.ID, "p-1", "allow"); err != nil || <-pp.got != "p-1:allow" {
		t.Fatalf("respond: %v", err)
	}
	upd(Update{PermissionDone: "p-1"})
	got, _ = v.e.Get(task.ID)
	if got.State != model.TaskRunning || len(got.Permissions) != 0 {
		t.Fatalf("%+v", got)
	}
	notified := false
	for _, ev := range v.bus.events() {
		notified = notified || ev.Kind == model.EvNotify
	}
	if !notified {
		t.Fatal("no notification published")
	}
}

type runnerFunc func(on func(Update)) Process

func (f runnerFunc) Start(_ context.Context, _ core.LaunchPlan, on func(Update)) (Process, error) {
	return f(on), nil
}

func TestHeadlessFailure(t *testing.T) {
	v := newEnv(t, Config{})
	task, _ := v.e.Propose(context.Background(), rootSes, prop(model.ModeHeadless))
	_, _ = v.e.Confirm(context.Background(), task.ID, nil)
	pr := v.run.proc(t, 0)
	pr.done <- Result{Text: "partial", Err: errors.New("exit 1")}
	got, _ := v.e.Wait(context.Background(), task.ID)
	if got.State != model.TaskFailed || !strings.Contains(got.Result, "partial") || !strings.Contains(got.Result, "exit 1") {
		t.Fatalf("%+v", got)
	}
}

func TestHeadlessSupplementQueueOrderAndResume(t *testing.T) {
	v := newEnv(t, Config{})
	task, _ := v.e.Propose(context.Background(), rootSes, prop(model.ModeHeadless))
	_, _ = v.e.Confirm(context.Background(), task.ID, nil)
	p0 := v.run.proc(t, 0)
	for _, txt := range []string{"first", "second", "third"} {
		if err := v.e.Supplement(task.ID, model.Supplement{Text: txt}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(v.ag.reqs()); n != 1 {
		t.Fatalf("queued supplements must not launch, launches=%d", n)
	}
	got, _ := v.e.Get(task.ID)
	for _, s := range got.Supplements {
		if s.Sent {
			t.Fatal("supplement sent while running")
		}
	}
	p0.finish("run1")
	p1 := v.run.proc(t, 1) // the resume run
	reqs := v.ag.reqs()
	if len(reqs) != 2 || reqs[1].Resume != "agent-sess-1" || reqs[1].Interactive {
		t.Fatalf("resume request: %+v", reqs)
	}
	first := strings.Index(reqs[1].Prompt, "first")
	second := strings.Index(reqs[1].Prompt, "second")
	third := strings.Index(reqs[1].Prompt, "third")
	if !(first >= 0 && first < second && second < third) {
		t.Fatalf("order wrong: %q", reqs[1].Prompt)
	}
	eventually(t, "sent flags", func() bool {
		g, _ := v.e.Get(task.ID)
		return g.Supplements[0].Sent && g.Supplements[2].Sent
	})
	if state(v, task.ID) != model.TaskRunning {
		t.Fatalf("state during resume: %s", state(v, task.ID))
	}
	p1.finish("run2")
	got, _ = v.e.Wait(context.Background(), task.ID)
	if got.State != model.TaskDone || got.Result != "run2" {
		t.Fatalf("%+v", got)
	}
}

func TestHeadlessSupplementAfterDoneResumes(t *testing.T) {
	v := newEnv(t, Config{})
	task, _ := v.e.Propose(context.Background(), rootSes, prop(model.ModeHeadless))
	_, _ = v.e.Confirm(context.Background(), task.ID, nil)
	v.run.proc(t, 0).finish("one")
	_, _ = v.e.Wait(context.Background(), task.ID)
	if err := v.e.Supplement(task.ID, model.Supplement{Text: "one more thing"}); err != nil {
		t.Fatal(err)
	}
	p1 := v.run.proc(t, 1)
	if r := v.ag.reqs()[1]; r.Resume != "agent-sess-1" || !strings.Contains(r.Prompt, "one more thing") {
		t.Fatalf("%+v", r)
	}
	p1.finish("two")
	got, _ := v.e.Wait(context.Background(), task.ID)
	if got.Result != "two" || got.State != model.TaskDone {
		t.Fatalf("%+v", got)
	}
}

func TestHeadlessInterruptKillsAndResumes(t *testing.T) {
	v := newEnv(t, Config{})
	task, _ := v.e.Propose(context.Background(), rootSes, prop(model.ModeHeadless))
	_, _ = v.e.Confirm(context.Background(), task.ID, nil)
	p0 := v.run.proc(t, 0)
	_ = v.e.Supplement(task.ID, model.Supplement{Text: "queued earlier"})
	if err := v.e.Supplement(task.ID, model.Supplement{Text: "now!", Interrupt: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p0.killed:
	case <-time.After(time.Second):
		t.Fatal("process not killed")
	}
	p1 := v.run.proc(t, 1)
	r := v.ag.reqs()[1]
	if r.Resume != "agent-sess-1" || strings.Index(r.Prompt, "queued earlier") > strings.Index(r.Prompt, "now!") {
		t.Fatalf("resume: %+v", r)
	}
	if state(v, task.ID) != model.TaskRunning {
		t.Fatalf("state %s", state(v, task.ID))
	}
	p1.finish("ok")
	got, _ := v.e.Wait(context.Background(), task.ID)
	if got.State != model.TaskDone {
		t.Fatalf("%+v", got)
	}
}

func TestHeadlessCancelKills(t *testing.T) {
	v := newEnv(t, Config{})
	task, _ := v.e.Propose(context.Background(), rootSes, prop(model.ModeHeadless))
	_, _ = v.e.Confirm(context.Background(), task.ID, nil)
	p0 := v.run.proc(t, 0)
	_ = v.e.Cancel(task.ID)
	select {
	case <-p0.killed:
	case <-time.After(time.Second):
		t.Fatal("not killed")
	}
	time.Sleep(20 * time.Millisecond)
	if state(v, task.ID) != model.TaskCancelled {
		t.Fatalf("state %s", state(v, task.ID))
	}
}

func TestUpdateFromHooks(t *testing.T) {
	v := newEnv(t, Config{})
	task, _ := v.e.Propose(context.Background(), rootSes, prop(model.ModeInteractive))
	task, _ = v.e.Confirm(context.Background(), task.ID, nil)
	if err := v.e.Update(model.Task{ID: task.ID, State: model.TaskBlocked}); err != nil {
		t.Fatal(err)
	}
	if state(v, task.ID) != model.TaskBlocked {
		t.Fatal("blocked not applied")
	}
	done := make(chan model.Task)
	go func() { g, _ := v.e.Wait(context.Background(), task.ID); done <- g }()
	time.Sleep(10 * time.Millisecond)
	_ = v.e.Update(model.Task{ID: task.ID, State: model.TaskDone, Result: "report"})
	select {
	case g := <-done:
		if g.Result != "report" {
			t.Fatalf("%+v", g)
		}
	case <-time.After(time.Second):
		t.Fatal("Wait did not return")
	}
	_ = v.e.Update(model.Task{ID: task.ID, State: model.TaskRunning})
	if state(v, task.ID) != model.TaskDone {
		t.Fatal("terminal state must stick")
	}
	if err := v.e.Update(model.Task{ID: "t-none"}); err == nil {
		t.Fatal("unknown task")
	}
}

func TestWaitContextCancel(t *testing.T) {
	v := newEnv(t, Config{})
	task, _ := v.e.Propose(context.Background(), rootSes, prop(""))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := v.e.Wait(ctx, task.ID); err == nil {
		t.Fatal("expected ctx error")
	}
	if _, err := v.e.Wait(context.Background(), "t-none"); err == nil {
		t.Fatal("unknown id")
	}
}

func TestPersistenceAndRestart(t *testing.T) {
	v := newEnv(t, Config{})
	ctx := context.Background()
	proposed, _ := v.e.Propose(ctx, rootSes, prop(model.ModeInteractive))
	running, _ := v.e.Propose(ctx, rootSes, prop(model.ModeHeadless))
	_, _ = v.e.Confirm(ctx, running.ID, nil)
	done, _ := v.e.Propose(ctx, rootSes, prop(model.ModeHeadless))
	_, _ = v.e.Confirm(ctx, done.ID, nil)
	v.run.proc(t, 1).finish("fin")
	_, _ = v.e.Wait(ctx, done.ID)
	_ = v.e.Supplement(done.ID, model.Supplement{Text: "keep me"}) // resumes, running again
	v.run.proc(t, 2)

	files, _ := filepath.Glob(filepath.Join(v.dir, "*.json"))
	if len(files) != 3 {
		t.Fatalf("expected one file per task, got %v", files)
	}
	v.e.Close()
	v.open(t, Config{}) // simulated restart
	list := v.e.List()
	if len(list) != 3 {
		t.Fatalf("reloaded %d", len(list))
	}
	if g, _ := v.e.Get(proposed.ID); g.State != model.TaskProposed {
		t.Fatalf("proposed: %+v", g)
	}
	for _, id := range []model.ID{running.ID, done.ID} {
		g, _ := v.e.Get(id)
		if g.State != model.TaskFailed || !strings.Contains(g.Result, RestartNote) {
			t.Fatalf("running task not failed on restart: %+v", g)
		}
	}
	if g, _ := v.e.Get(done.ID); len(g.Supplements) != 1 || g.Supplements[0].Text != "keep me" {
		t.Fatalf("supplements lost: %+v", g.Supplements)
	}
	if v.e.AgentRef(running.ID) != "agent-sess-1" {
		t.Fatal("agent ref lost")
	}
	// A failed headless task with an agent ref can still be resumed.
	if err := v.e.Supplement(running.ID, model.Supplement{Text: "continue"}); err != nil {
		t.Fatal(err)
	}
	if r := v.ag.reqs(); r[len(r)-1].Resume != "agent-sess-1" {
		t.Fatalf("resume after restart: %+v", r[len(r)-1])
	}
	// Propose again to the reloaded engine; the task can still be confirmed.
	if _, err := v.e.Confirm(ctx, proposed.ID, nil); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(v.dir, "nothing.json"))
}

func TestParseStreamLine(t *testing.T) {
	cases := []struct {
		line, ref, text string
		final           bool
	}{
		{`{"type":"system","session_id":"abc"}`, "abc", "", false},
		{`{"type":"result","result":"done!","session_id":"abc"}`, "abc", "done!", true},
		{`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]},"session_id":"abc"}`, "abc", "hi", false},
		{`{"type":"thread.started","thread_id":"th1"}`, "th1", "", false},
		{`{"type":"item.completed","item":{"type":"agent_message","text":"yo"}}`, "", "yo", false},
		{`not json`, "", "", false},
	}
	for _, c := range cases {
		ref, text, final := ParseStreamLine(c.line)
		if ref != c.ref || text != c.text || final != c.final {
			t.Errorf("%s -> %q %q %v", c.line, ref, text, final)
		}
	}
}

func TestRenderHandoffGolden(t *testing.T) {
	task := model.Task{
		ID: "t-abc123def456", Title: "Fix concurrent logout", Goal: "Make logout safe under concurrency.",
		DoneWhen: "go test -race ./auth/... passes", Mode: model.ModeInteractive,
		Handoff: model.HandoffPacket{
			Summary: "We found a race between Logout and Refresh.",
			Files: []model.FileRef{{Path: "auth/session.go", StartLine: 40, EndLine: 88}, {Path: "auth/rotate.go", StartLine: 12},
				{Path: "README.md"}},
			Logs:      []string{"WARNING: DATA RACE\nRead at 0x00c000"},
			Artifacts: []model.ID{"a-0123456789ab"},
			Images:    []string{"/home/u/.cce/attachments/s1/shot.png"},
			Notes:     "Do not touch the DB schema.",
		},
		Supplements: []model.Supplement{{Text: "also add a test", Images: []string{"/x.png"}}},
	}
	got := RenderHandoff(task)
	headless := task
	headless.Mode = model.ModeHeadless
	got += "\n=====\n" + RenderHandoff(headless)
	golden := filepath.Join("testdata", "handoff.golden.md")
	if *update {
		_ = os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != got {
		t.Fatalf("handoff differs from golden; run go test -update\n%s", got)
	}
}
