package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/patyhank/cc-engine/ext/council"
	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/ipc"
	"github.com/patyhank/cc-engine/internal/mcp"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ---- fakes

type fakeTerm struct {
	mu     sync.Mutex
	pasted []string
	sent   []string
	closed bool
}

func (f *fakeTerm) Paste(s string) { f.mu.Lock(); f.pasted = append(f.pasted, s); f.mu.Unlock() }
func (f *fakeTerm) Send(b []byte)  { f.mu.Lock(); f.sent = append(f.sent, string(b)); f.mu.Unlock() }
func (f *fakeTerm) Close() error   { f.mu.Lock(); f.closed = true; f.mu.Unlock(); return nil }
func (f *fakeTerm) pastes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.pasted...)
}

type fakeClip struct {
	data map[transfer.Format][]byte
}

func (c fakeClip) Formats() []transfer.Format {
	var fs []transfer.Format
	for f := range c.data {
		fs = append(fs, f)
	}
	return fs
}
func (c fakeClip) Read(f transfer.Format) ([]byte, error) {
	if b, ok := c.data[f]; ok {
		return b, nil
	}
	return nil, errors.New("no format")
}

type pasteSink struct{ got []string }

func (p *pasteSink) Paste(s string) { p.got = append(p.got, s) }

func newTestServices(t *testing.T) (*Services, *fakeTerm) {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	ft := &fakeTerm{}
	var spec termSpec
	svc, err := Wire(Deps{}, func(s termSpec) (ptyConn, error) { spec = s; return ft, nil })
	if err != nil {
		t.Fatal(err)
	}
	_ = spec
	svc.Sessions.submitDelay = 0
	return svc, ft
}

func openTest(t *testing.T, svc *Services) model.Session {
	t.Helper()
	dir := t.TempDir()
	p, err := svc.Projects.Create("proj", dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := svc.Sessions.Open(context.Background(), core.OpenRequest{Project: p.ID, Folder: dir, Dir: dir, Agent: model.AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func hook(id model.ID, name, msg string) model.Event {
	raw, _ := json.Marshal(model.HookEvent{Agent: model.AgentClaude, Name: name, Message: msg})
	return model.Event{Kind: model.EvHook, Session: id, Data: raw}
}

// ---- tab grouping

func TestGroupTabs(t *testing.T) {
	t0 := time.Now()
	projects := []model.Project{{ID: "p1", Name: "shop"}, {ID: "p2", Name: "docs"}, {ID: "p3", Name: "empty"}}
	sessions := []model.Session{
		{ID: "s3", Project: "p2", Created: t0},
		{ID: "s2", Project: "p1", Created: t0.Add(2 * time.Second)},
		{ID: "s1", Project: "p1", Created: t0.Add(time.Second)},
		{ID: "s4", Project: "gone", Created: t0},
	}
	g := groupTabs(sessions, projects, "p3")
	var names []string
	for _, x := range g {
		names = append(names, string(x.Project.ID))
	}
	want := []string{"p1", "p2", "p3", "gone"}
	if len(names) != len(want) {
		t.Fatalf("groups = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("groups = %v, want %v", names, want)
		}
	}
	if g[0].Tabs[0].ID != "s1" || g[0].Tabs[1].ID != "s2" {
		t.Fatalf("tabs not ordered by creation: %+v", g[0].Tabs)
	}
	if len(g[2].Tabs) != 0 {
		t.Fatal("active empty project should have a chip and no tabs")
	}
	// Without the active project the empty one disappears.
	if n := len(groupTabs(sessions, projects, "")); n != 3 {
		t.Fatalf("groups without active = %d, want 3", n)
	}
	order := flatTabs(g)
	if len(order) != 4 || order[0] != "s1" {
		t.Fatalf("flatTabs = %v", order)
	}
}

func TestCycleTab(t *testing.T) {
	o := []model.ID{"a", "b", "c"}
	if cycleTab(o, "c", 1) != "a" || cycleTab(o, "a", -1) != "c" || cycleTab(o, "b", 1) != "c" {
		t.Fatal("cycle wrap")
	}
	if cycleTab(o, "zz", 1) != "a" || cycleTab(o, "zz", -1) != "c" || cycleTab(nil, "a", 1) != "" {
		t.Fatal("cycle without current")
	}
}

// ---- sessions

func TestOpenAddsOtherFoldersAsExtraDirs(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	var seen core.LaunchRequest
	ag := &recordAgents{fallbackAgents: fallbackAgents{}, seen: &seen}
	ft := &fakeTerm{}
	svc, err := Wire(Deps{Agents: ag}, func(termSpec) (ptyConn, error) { return ft, nil })
	if err != nil {
		t.Fatal(err)
	}
	a, b := t.TempDir(), t.TempDir()
	p, _ := svc.Projects.Create("two", a, b)
	s, err := svc.Sessions.Open(context.Background(), core.OpenRequest{Project: p.ID, Folder: a, Agent: model.AgentCodex})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.ExtraDirs) != 1 || !sameDir(seen.ExtraDirs[0], b) || !seen.Interactive || seen.Session != s.ID {
		t.Fatalf("launch request = %+v", seen)
	}
	if s.Title != agentNames[model.AgentCodex] || s.State != model.StateIdle {
		t.Fatalf("session = %+v", s)
	}
}

type recordAgents struct {
	fallbackAgents
	seen *core.LaunchRequest
}

func (r *recordAgents) Launch(ctx context.Context, req core.LaunchRequest) (core.LaunchPlan, error) {
	*r.seen = req
	return r.fallbackAgents.Launch(ctx, req)
}

func TestSendIdleDeliversImmediately(t *testing.T) {
	svc, ft := newTestServices(t)
	s := openTest(t, svc)
	if err := svc.Sessions.Send(s.ID, "hello", true); err != nil {
		t.Fatal(err)
	}
	if got := ft.pastes(); len(got) != 1 || got[0] != "hello" {
		t.Fatalf("pasted %v", got)
	}
	if got, _ := svc.Sessions.Get(s.ID); got.State != model.StateWorking {
		t.Fatalf("state after send = %s", got.State)
	}
}

func TestQueueHoldsUntilStop(t *testing.T) {
	svc, ft := newTestServices(t)
	s := openTest(t, svc)
	m := svc.Sessions
	m.HandleHook(hook(s.ID, "UserPromptSubmit", ""))
	_ = m.Send(s.ID, "one", true)
	_ = m.Send(s.ID, "two", true)
	if len(ft.pastes()) != 0 || m.Queued(s.ID) != 2 {
		t.Fatalf("busy session must hold sends: pasted=%v queued=%d", ft.pastes(), m.Queued(s.ID))
	}
	// A permission prompt is not idle.
	m.HandleHook(hook(s.ID, "Notification", "Claude needs your permission to use Bash"))
	if len(ft.pastes()) != 0 {
		t.Fatal("blocked session must not receive queued text")
	}
	// Stop drains one at a time: the agent is busy again after the first.
	m.HandleHook(hook(s.ID, "Stop", ""))
	if got := ft.pastes(); len(got) != 1 || got[0] != "one" || m.Queued(s.ID) != 1 {
		t.Fatalf("after first Stop: pasted=%v queued=%d", got, m.Queued(s.ID))
	}
	m.HandleHook(hook(s.ID, "Stop", ""))
	if got := ft.pastes(); len(got) != 2 || got[1] != "two" || m.Queued(s.ID) != 0 {
		t.Fatalf("after second Stop: pasted=%v", got)
	}
	// The idle-input nudge counts as idle.
	m.HandleHook(hook(s.ID, "Notification", "Claude is waiting for your input"))
	if got, _ := m.Get(s.ID); got.State != model.StateIdle {
		t.Fatalf("state = %s", got.State)
	}
}

func TestSendNoQueueInterrupts(t *testing.T) {
	svc, ft := newTestServices(t)
	s := openTest(t, svc)
	svc.Sessions.SetState(s.ID, model.StateWorking)
	_ = svc.Sessions.Send(s.ID, "now", false)
	if got := ft.pastes(); len(got) != 1 || got[0] != "now" {
		t.Fatalf("pasted %v", got)
	}
}

func TestSendToEndedSession(t *testing.T) {
	svc, _ := newTestServices(t)
	s := openTest(t, svc)
	svc.Sessions.exited(s.ID, 1)
	if got, _ := svc.Sessions.Get(s.ID); got.State != model.StateError {
		t.Fatalf("state = %s", got.State)
	}
	if err := svc.Sessions.Send(s.ID, "x", true); err == nil {
		t.Fatal("expected error for an ended session")
	}
	if err := svc.Sessions.Send("nope", "x", true); err == nil {
		t.Fatal("expected error for an unknown session")
	}
}

func TestHookRecordsAgentRefAndCloseCleansUp(t *testing.T) {
	svc, ft := newTestServices(t)
	s := openTest(t, svc)
	raw, _ := json.Marshal(model.HookEvent{Name: "SessionStart", AgentRef: "abc", Transcript: "/t.jsonl"})
	svc.Sessions.HandleHook(model.Event{Kind: model.EvHook, Session: s.ID, Data: raw})
	got, _ := svc.Sessions.Get(s.ID)
	if got.AgentRef != "abc" || got.Transcript != "/t.jsonl" {
		t.Fatalf("session = %+v", got)
	}
	svc.Sessions.Close(s.ID)
	if !ft.closed || len(svc.Sessions.List()) != 0 {
		t.Fatal("close should close the PTY and drop the tab")
	}
}

func TestWatchUsesBus(t *testing.T) {
	svc, _ := newTestServices(t)
	s := openTest(t, svc)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Sessions.Watch(ctx)
	svc.Bus.Publish(hook(s.ID, "UserPromptSubmit", ""))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got, _ := svc.Sessions.Get(s.ID); got.State == model.StateWorking {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("hook on the bus did not update the session")
}

// ---- paste

func TestImagePaste(t *testing.T) {
	dir := t.TempDir()
	img := fakeClip{data: map[transfer.Format][]byte{transfer.PNG: []byte("\x89PNG")}}
	dirFn := func() string { return dir }

	sink := &pasteSink{}
	if !handleImagePaste(img, model.AgentClaude, dirFn, sink, nil) {
		t.Fatal("claude: the hook must paste the saved image path")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.png"))
	if len(files) != 1 || len(sink.got) != 1 || sink.got[0] != files[0] {
		t.Fatalf("claude: files=%v pasted=%v", files, sink.got)
	}

	sink = &pasteSink{}
	if !handleImagePaste(img, model.AgentCodex, dirFn, sink, nil) {
		t.Fatal("codex: hook should take the paste")
	}
	if len(sink.got) != 1 || filepath.Dir(sink.got[0]) != dir {
		t.Fatalf("codex: pasted %v", sink.got)
	}
	if b, err := os.ReadFile(sink.got[0]); err != nil || string(b) != "\x89PNG" {
		t.Fatalf("saved file: %q %v", b, err)
	}

	text := fakeClip{data: map[transfer.Format][]byte{transfer.Text: []byte("hi")}}
	both := fakeClip{data: map[transfer.Format][]byte{transfer.Text: []byte("hi"), transfer.PNG: []byte("x")}}
	for _, c := range []fakeClip{text, both} {
		if handleImagePaste(c, model.AgentCodex, func() string { t.Fatal("dir must be lazy"); return "" }, sink, nil) {
			t.Fatal("clipboards with text are left to the terminal")
		}
	}
}

func TestSaveDataURL(t *testing.T) {
	dir := t.TempDir()
	url := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("pngdata"))
	p, err := saveDataURL(dir, url)
	if err != nil || filepath.Ext(p) != ".png" {
		t.Fatalf("%q %v", p, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "pngdata" {
		t.Fatalf("content %q", b)
	}
	if _, err := saveDataURL(dir, "http://x"); err == nil {
		t.Fatal("expected error")
	}
}

// ---- bindings

func call(t *testing.T, b *Bindings, method string, args any) any {
	t.Helper()
	raw, _ := json.Marshal(args)
	out, err := b.Call(context.Background(), method, raw)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return out
}

func TestBindingsContract(t *testing.T) {
	svc, ft := newTestServices(t)
	s := openTest(t, svc)
	b := NewBindings(svc)
	for _, m := range []string{"projects.list", "sessions.list", "output.list", "tasks.list", "tasks.get", "tasks.confirm",
		"tasks.hold", "tasks.cancel", "tasks.supplement", "artifacts.list", "artifacts.get", "artifacts.comment",
		"artifacts.send", "agents.list", "attachments.save", "ui.focusSession", "ui.zoom", "ui.cardsSize"} {
		found := false
		for _, x := range b.Methods() {
			found = found || x == m
		}
		if !found {
			t.Errorf("missing contract method %s", m)
		}
	}
	if l := call(t, b, "sessions.list", nil).([]model.Session); len(l) != 1 {
		t.Fatalf("sessions.list = %v", l)
	}
	if l := call(t, b, "projects.list", nil).([]model.Project); len(l) != 1 {
		t.Fatalf("projects.list = %v", l)
	}
	if _, err := b.Call(context.Background(), "cce.nope", nil); err == nil {
		t.Fatal("unknown method must fail")
	}

	// tasks + supplements through the in-memory fallback
	task, _ := svc.Tasks.Propose(context.Background(), s.ID, extapi.Proposal{Title: "t", Goal: "g", Project: s.Project})
	if l := call(t, b, "tasks.list", map[string]any{"project": s.Project}).([]model.Task); len(l) != 1 {
		t.Fatalf("tasks.list = %v", l)
	}
	if l := call(t, b, "tasks.list", map[string]any{"project": "other"}).([]model.Task); len(l) != 0 {
		t.Fatalf("tasks.list other = %v", l)
	}
	call(t, b, "tasks.supplement", map[string]any{"id": task.ID, "text": "more", "interrupt": false})
	got, _ := svc.Tasks.Get(task.ID)
	if len(got.Supplements) != 1 || got.Supplements[0].Text != "more" {
		t.Fatalf("supplement not stored: %+v", got.Supplements)
	}
	call(t, b, "tasks.confirm", map[string]any{"id": task.ID})
	if got, _ := svc.Tasks.Get(task.ID); got.State != model.TaskQueued {
		t.Fatalf("state = %s", got.State)
	}

	// attachments
	res := call(t, b, "attachments.save", map[string]any{
		"dataURL": "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("x")), "session": s.ID,
	}).(map[string]string)
	if _, err := os.Stat(res["path"]); err != nil {
		t.Fatal(err)
	}

	// artifacts: comment then send to a running (idle) session
	art, _ := svc.Artifacts.Create(context.Background(), model.Artifact{
		Title: "計畫", Project: s.Project, Session: s.ID, Kind: model.KindMarkdown,
		Versions: []model.ArtifactVersion{{Files: map[string][]byte{"index": []byte("# x")}}},
	})
	call(t, b, "artifacts.comment", map[string]any{"id": art.ID, "version": 1, "anchor": "L3", "text": "改這裡"})
	call(t, b, "artifacts.send", map[string]any{"id": art.ID, "target": map[string]any{"session": s.ID}})
	if p := ft.pastes(); len(p) != 1 || !contains2(p[0], "改這裡") || !contains2(p[0], "L3") {
		t.Fatalf("pasted %v", p)
	}
	if _, err := b.Call(context.Background(), "artifacts.send", mustJSON(map[string]any{"id": art.ID, "target": map[string]any{"session": s.ID}})); err == nil {
		t.Fatal("second send has no unsent comments and must fail")
	}

	var focused model.ID
	b.FocusSession = func(id model.ID) { focused = id }
	call(t, b, "ui.focusSession", map[string]any{"id": s.ID})
	if focused != s.ID {
		t.Fatal("focusSession not forwarded")
	}
}

func mustJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func contains2(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// ---- ipc handler

func TestHandlerHookPublishesAndDrivesState(t *testing.T) {
	svc, _ := newTestServices(t)
	s := openTest(t, svc)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Sessions.Watch(ctx)
	ch, off := svc.Bus.Subscribe(model.EvHook)
	defer off()
	h := NewHandler(svc)
	payload := json.RawMessage(`{"session_id":"native-1","transcript_path":"/t.jsonl","cwd":"x","prompt":"hi"}`)
	if _, err := h.Hook(ctx, ipc.HookRequest{Agent: "claude", Event: "UserPromptSubmit", Session: string(s.ID), Payload: payload}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-ch:
		var he model.HookEvent
		_ = json.Unmarshal(ev.Data, &he)
		if he.Name != "UserPromptSubmit" || he.AgentRef != "native-1" || he.Prompt != "hi" || ev.Session != s.ID {
			t.Fatalf("event = %+v / %+v", ev, he)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no hook event on the bus")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got, _ := svc.Sessions.Get(s.ID); got.State == model.StateWorking && got.AgentRef == "native-1" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("session did not follow the hook")
}

func TestHandlerMCP(t *testing.T) {
	svc, _ := newTestServices(t)
	s := openTest(t, svc)
	h := NewHandler(svc)
	tools, _ := h.MCPTools(context.Background(), string(s.ID))
	if len(tools) < len(mcp.CoreTools()) || tools[0].Name != "delegate" || !json.Valid(tools[0].InputSchema) {
		t.Fatalf("tools = %+v", tools)
	}
	call := func(name, args string) ipc.CallResult {
		res, err := h.MCPCall(context.Background(), ipc.CallRequest{Session: string(s.ID), Name: name, Arguments: json.RawMessage(args)})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res
	}
	res := call("delegate", `{"title":"修 bug","goal":"fix it","isolate":true,"summary":"ctx"}`)
	if res.IsError {
		t.Fatalf("delegate: %+v", res)
	}
	if out := svc.Output.List(s.ID, 0); len(out) != 1 || out[0].Kind != model.OutHandoff || out[0].Ref == "" || out[0].Text != "修 bug" {
		t.Fatalf("handoff output item = %+v", out)
	}
	l := svc.Tasks.List()
	if len(l) != 1 || l[0].Title != "修 bug" || l[0].Project != s.Project || l[0].ProposedBy != s.ID || l[0].Handoff.Summary != "ctx" {
		t.Fatalf("tasks = %+v", l)
	}
	if res := call("delegate", `{}`); !res.IsError {
		t.Fatal("missing title/goal must be an error result")
	}
	if res := call("nope", ``); !res.IsError {
		t.Fatal("unknown tool must be an error result")
	}
	// task_report ends the task with the agent's summary; task_get shows it.
	if res := call("task_report", `{"id":"`+string(l[0].ID)+`","summary":"all done"}`); res.IsError {
		t.Fatalf("task_report: %+v", res)
	}
	if got, _ := svc.Tasks.Get(l[0].ID); got.State != model.TaskDone || got.Result != "all done" {
		t.Fatalf("task after report = %+v", got)
	}
	if res := call("task_get", `{"id":"`+string(l[0].ID)+`"}`); res.IsError || !strings.Contains(res.Content[0].Text, "all done") {
		t.Fatalf("task_get: %+v", res)
	}
	// artifacts and listings route to the stores.
	if res := call("artifact_create", `{"kind":"markdown","title":"plan","files":{"index":"# hi"}}`); res.IsError {
		t.Fatalf("artifact_create: %+v", res)
	}
	if arts := svc.Artifacts.List(s.ID); len(arts) != 1 || arts[0].Session != s.ID || arts[0].Project != s.Project {
		t.Fatalf("artifacts = %+v", arts)
	}
	if res := call("sessions_list", `{}`); res.IsError || !strings.Contains(res.Content[0].Text, string(s.ID)) {
		t.Fatalf("sessions_list: %+v", res)
	}
	if res := call("projects_list", ``); res.IsError || !strings.Contains(res.Content[0].Text, "proj") {
		t.Fatalf("projects_list: %+v", res)
	}
}

func TestFrontendPlaceholder(t *testing.T) {
	f := newFrontend(nil)
	file, err := f.Open("output.html")
	if err != nil {
		t.Fatalf("missing pages must get a placeholder: %v", err)
	}
	file.Close()
	if _, err := f.Open("missing.js"); err == nil {
		t.Fatal("only html pages get placeholders")
	}
}

// ---- real wiring

func TestWireRealExtensionsAndAssets(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	svc, err := WireReal(Deps{RelayExe: "cc-engine"}, func(termSpec) (ptyConn, error) { return &fakeTerm{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	var board, hall, kind bool
	for _, v := range svc.Extensions.Views() {
		board = board || (v.Ext == "ext.council" && v.Panel.ID == "council.board" && !v.Tab)
		hall = hall || (v.Ext == "ext.council" && v.Panel.ID == "council.hall" && v.Tab)
	}
	for _, k := range svc.Extensions.ArtifactKinds() {
		kind = kind || k.Kind == "council"
	}
	if !board || !hall || !kind {
		t.Fatalf("views/kinds missing: board=%v hall=%v kind=%v", board, hall, kind)
	}
	// extension pages are served under /ext/<id>/...
	f := newFrontend(svc.Extensions)
	file, err := f.Open("ext/ext.council/panel/council.board/board.html")
	if err != nil {
		t.Fatalf("ext asset: %v", err)
	}
	file.Close()
	if _, err := f.Open("ext/ext.council/panel/nope/board.html"); err == nil {
		t.Fatal("unknown view must not be served")
	}
	// a page call reaches the extension's ViewHandler
	b := NewBindings(svc)
	got, err := b.Call(context.Background(), "ext.call", json.RawMessage(`{"ext":"ext.council","view":"council.board","method":"list","args":{}}`))
	if err != nil {
		t.Fatalf("ext.call: %v", err)
	}
	if _, ok := got.([]council.Summary); !ok && got != nil {
		t.Fatalf("ext.call list = %#v", got)
	}
	if _, err := b.Call(context.Background(), "ext.call", json.RawMessage(`{"ext":"ext.nope","method":"x"}`)); err == nil {
		t.Fatal("unknown extension must fail")
	}
	// the core tools and the extensions' tools are both listed
	tools, _ := NewHandler(svc).MCPTools(context.Background(), "s-x")
	names := map[string]bool{}
	for _, tl := range tools {
		names[tl.Name] = true
	}
	for _, want := range []string{"delegate", "task_report", "artifact_create", "council_start", "rootcause_analyze"} {
		if !names[want] {
			t.Errorf("tool %s not offered (have %v)", want, names)
		}
	}
}

func TestHookDrivesTaskAndTranscript(t *testing.T) {
	svc, _ := newTestServices(t)
	dir := t.TempDir()
	p, _ := svc.Projects.Create("proj", dir)
	task, err := svc.Tasks.Propose(context.Background(), "", extapi.Proposal{Title: "t", Goal: "g", Project: p.ID, Folder: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Tasks.Confirm(context.Background(), task.ID, nil); err != nil {
		t.Fatal(err)
	}
	s, err := svc.Sessions.Open(context.Background(), core.OpenRequest{Project: p.ID, Folder: dir, Dir: dir, Agent: model.AgentClaude, Task: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	svc.Tasks.Update(model.Task{ID: task.ID, State: model.TaskRunning, Session: s.ID})
	raw, _ := json.Marshal(model.HookEvent{Agent: model.AgentClaude, Name: "Notification", Message: "permission needed", Transcript: filepath.Join(dir, "t.jsonl")})
	svc.Sessions.HandleHook(model.Event{Kind: model.EvHook, Session: s.ID, Data: raw})
	if got, _ := svc.Tasks.Get(task.ID); got.State != model.TaskBlocked {
		t.Fatalf("notification must block the task, got %s", got.State)
	}
	if got, _ := svc.Sessions.Get(s.ID); got.Transcript == "" {
		t.Fatal("transcript path not recorded")
	}
	raw, _ = json.Marshal(model.HookEvent{Agent: model.AgentClaude, Name: "SessionEnd"})
	svc.Sessions.HandleHook(model.Event{Kind: model.EvHook, Session: s.ID, Data: raw})
	if got, _ := svc.Tasks.Get(task.ID); got.State != model.TaskDone {
		t.Fatalf("session end must finish the task, got %s", got.State)
	}
}
