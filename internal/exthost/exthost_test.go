package exthost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/artifacts"
	"github.com/patyhank/cc-engine/internal/bus"
	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

type fakeSessions struct {
	core.Sessions
	sent []string
}

func (f *fakeSessions) List() []model.Session { return []model.Session{{ID: "s1"}} }
func (f *fakeSessions) Send(id model.ID, text string, queue bool) error {
	f.sent = append(f.sent, text)
	return nil
}

type fakeProjects struct{ core.Projects }

func (fakeProjects) List() []model.Project { return []model.Project{{ID: "p1"}} }

type fakeAgents struct{ core.Agents }

func (fakeAgents) Complete(context.Context, extapi.CompleteRequest) (extapi.CompleteResponse, error) {
	return extapi.CompleteResponse{Text: "hi"}, nil
}

type fakeUI struct {
	mu    sync.Mutex
	posts []string
	stat  []string
}

func (u *fakeUI) Notify(string, model.Notification)                             {}
func (u *fakeUI) SetStatus(ext, item, text string)                              { u.stat = append(u.stat, ext+"/"+item+"="+text) }
func (u *fakeUI) Decorate(string, model.ID, model.OutputItem)                   {}
func (u *fakeUI) Confirm(context.Context, string, string, string) (bool, error) { return true, nil }
func (u *fakeUI) Post(ext, view string, msg any) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	b, _ := json.Marshal(msg)
	u.posts = append(u.posts, ext+"/"+view+":"+string(b))
	return nil
}

type fakeSettings map[string]any

func (f fakeSettings) Section(id string) (any, bool) { v, ok := f[id]; return v, ok }

// testExt is configurable.
type testExt struct {
	man       extapi.Manifest
	activate  func(h extapi.Host) error
	hookFn    func(ev model.HookEvent)
	deact     int
	activated int
	host      extapi.Host
}

func (e *testExt) Manifest() extapi.Manifest { return e.man }
func (e *testExt) Activate(_ context.Context, h extapi.Host) error {
	e.activated++
	e.host = h
	if e.activate != nil {
		return e.activate(h)
	}
	return nil
}
func (e *testExt) Deactivate() error { e.deact++; return nil }
func (e *testExt) OnHook(_ context.Context, _ extapi.Host, ev model.HookEvent, _ model.ID) {
	e.hookFn(ev)
}

func setup(t *testing.T) (*Manager, *fakeUI, *artifacts.Store, *bus.Bus, *fakeSessions) {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	b := bus.New()
	st, err := artifacts.New(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	ui := &fakeUI{}
	ss := &fakeSessions{}
	m := New(Deps{Projects: fakeProjects{}, Agents: fakeAgents{}, Sessions: ss, Artifacts: st, Bus: b, UI: ui,
		Settings: fakeSettings{}})
	return m, ui, st, b, ss
}

func TestPermissions(t *testing.T) {
	m, _, _, _, ss := setup(t)
	noperm := &testExt{man: extapi.Manifest{ID: "ext.none"}}
	full := &testExt{man: extapi.Manifest{ID: "ext.full", Permissions: []extapi.Permission{extapi.PermCallModels, extapi.PermReadProject, extapi.PermWriteProject, extapi.PermWriteArtifacts}}}
	for _, e := range []*testExt{noperm, full} {
		if err := m.Register(e); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	h := noperm.host
	if _, err := h.Agents().Complete(ctx, extapi.CompleteRequest{}); !errors.Is(err, ErrPermission) {
		t.Fatalf("complete: %v", err)
	}
	var pe *PermissionError
	if _, err := h.Agents().List(ctx); !errors.As(err, &pe) || pe.Perm != extapi.PermCallModels || pe.Ext != "ext.none" {
		t.Fatalf("%v", err)
	}
	if err := h.Sessions().Send("s1", "x", false); !errors.Is(err, ErrPermission) || len(ss.sent) != 0 {
		t.Fatal("send not denied")
	}
	if h.Projects().List() != nil || h.Sessions().List() != nil {
		t.Fatal("reads not denied")
	}
	if _, err := h.Artifacts().Create(ctx, model.Artifact{}); !errors.Is(err, ErrPermission) {
		t.Fatal("artifact create not denied")
	}
	if _, err := h.Tasks().Propose(ctx, "s1", extapi.Proposal{}); !errors.Is(err, ErrPermission) {
		t.Fatal("propose not denied")
	}
	f := full.host
	if r, err := f.Agents().Complete(ctx, extapi.CompleteRequest{}); err != nil || r.Text != "hi" {
		t.Fatal(err)
	}
	if len(f.Projects().List()) != 1 || len(f.Sessions().List()) != 1 {
		t.Fatal("reads failed")
	}
	if err := f.Sessions().Send("s1", "x", false); err != nil || len(ss.sent) != 1 {
		t.Fatal(err)
	}
	a, err := f.Artifacts().Create(ctx, model.Artifact{Kind: model.KindMarkdown, Versions: []model.ArtifactVersion{{Files: map[string][]byte{"index": []byte("x")}}}})
	if err != nil || a.Versions[0].Author != "ext.full" {
		t.Fatalf("%v %+v", err, a.Versions)
	}
	if _, ok := f.Artifacts().Get(a.ID); !ok {
		t.Fatal("get")
	}
}

func TestToolNamingRouting(t *testing.T) {
	m, _, _, _, _ := setup(t)
	var gotCaller model.ID
	var gotIn string
	e := &testExt{man: extapi.Manifest{ID: "ext.council", Contributes: extapi.Contributes{MCPTools: []extapi.MCPTool{
		{Name: "start", Description: "d", Handle: func(_ context.Context, _ extapi.Host, c model.ID, in json.RawMessage) (any, error) {
			gotCaller, gotIn = c, string(in)
			return map[string]int{"n": 1}, nil
		}},
		{Name: "fail", Handle: func(context.Context, extapi.Host, model.ID, json.RawMessage) (any, error) {
			return nil, errors.New("boom")
		}},
		{Name: "crash", Handle: func(context.Context, extapi.Host, model.ID, json.RawMessage) (any, error) { panic("oops") }},
	}}}}
	if err := m.Register(e); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, td := range m.Tools() {
		names = append(names, td.Name)
		if !json.Valid(td.InputSchema) {
			t.Fatal("schema")
		}
	}
	if strings.Join(names, ",") != "council_crash,council_fail,council_start" {
		t.Fatal(names)
	}
	list, call := m.AsMCP()
	if len(list()) != 3 {
		t.Fatal("AsMCP list")
	}
	r, err := call(context.Background(), "s9", "council_start", json.RawMessage(`{"a":1}`))
	if err != nil || r.IsError || !strings.Contains(r.Text, "\"n\": 1") || gotCaller != "s9" || gotIn != `{"a":1}` {
		t.Fatalf("%+v %v %v %q", r, err, gotCaller, gotIn)
	}
	if r, _ := call(context.Background(), "s", "council_fail", nil); !r.IsError || r.Text != "boom" {
		t.Fatalf("%+v", r)
	}
	if r, err := call(context.Background(), "s", "council_crash", nil); err != nil || !r.IsError || !strings.Contains(r.Text, "oops") {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := call(context.Background(), "s", "start", nil); !errors.Is(err, ErrUnknownTool) {
		t.Fatal("unprefixed name routed")
	}
	if _, err := call(context.Background(), "s", "other_start", nil); !errors.Is(err, ErrUnknownTool) {
		t.Fatal("unknown routed")
	}
	// disabling removes the tools
	if err := m.SetEnabled("ext.council", false); err != nil {
		t.Fatal(err)
	}
	if len(m.Tools()) != 0 {
		t.Fatal("tools of disabled ext still listed")
	}
	if _, err := call(context.Background(), "s", "council_start", nil); !errors.Is(err, ErrUnknownTool) {
		t.Fatal("disabled tool routed")
	}
}

func TestCommands(t *testing.T) {
	m, _, _, _, _ := setup(t)
	var got extapi.CommandContext
	e := &testExt{man: extapi.Manifest{ID: "ext.council", Contributes: extapi.Contributes{Commands: []extapi.Command{
		{ID: "council.open", Title: "開議會", Keybinding: "Ctrl+Shift+K", Run: func(_ context.Context, h extapi.Host, c extapi.CommandContext) error { got = c; return nil }},
		{ID: "council.bad", Title: "x", Run: func(context.Context, extapi.Host, extapi.CommandContext) error { panic("x") }},
	}}}}
	_ = m.Register(e)
	if cs := m.Commands(); len(cs) != 2 || cs[0].Keybinding != "Ctrl+Shift+K" {
		t.Fatalf("%+v", cs)
	}
	if err := m.RunCommand(context.Background(), "council.open", extapi.CommandContext{Project: "p1"}); err != nil || got.Project != "p1" {
		t.Fatal(err)
	}
	if err := m.RunCommand(context.Background(), "council.bad", extapi.CommandContext{}); err == nil {
		t.Fatal("panic not turned into error")
	}
	if err := m.RunCommand(context.Background(), "nope", extapi.CommandContext{}); !errors.Is(err, ErrUnknownCommand) {
		t.Fatal(err)
	}
}

func TestHookPanicIsolation(t *testing.T) {
	m, _, _, b, _ := setup(t)
	var mu sync.Mutex
	var seen []string
	good := &testExt{man: extapi.Manifest{ID: "ext.good", Contributes: extapi.Contributes{Hooks: []string{"Stop"}}},
		hookFn: func(ev model.HookEvent) { mu.Lock(); seen = append(seen, "good:"+ev.Name); mu.Unlock() }}
	bad := &testExt{man: extapi.Manifest{ID: "ext.bad", Contributes: extapi.Contributes{Hooks: []string{"Stop", "PreToolUse"}}},
		hookFn: func(model.HookEvent) { panic("hook boom") }}
	other := &testExt{man: extapi.Manifest{ID: "ext.other", Contributes: extapi.Contributes{Hooks: []string{"PreToolUse"}}},
		hookFn: func(ev model.HookEvent) { mu.Lock(); seen = append(seen, "other:"+ev.Name); mu.Unlock() }}
	for _, e := range []*testExt{bad, good, other} {
		_ = m.Register(e)
	}
	m.Hook(context.Background(), model.HookEvent{Name: "Stop"}, "s1")
	if strings.Join(seen, ",") != "good:Stop" {
		t.Fatalf("%v", seen)
	}
	// via the bus
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.Start(ctx)
	data, _ := json.Marshal(model.HookEvent{Name: "PreToolUse"})
	deadline := time.Now().Add(2 * time.Second)
	for {
		b.Publish(model.Event{Kind: model.EvHook, Data: data})
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 2 || seen[1] != "other:PreToolUse" {
		t.Fatalf("%v", seen)
	}
}

func TestEnableDisablePersist(t *testing.T) {
	m, _, st, _, _ := setup(t)
	e := &testExt{man: extapi.Manifest{ID: "ext.x", Contributes: extapi.Contributes{
		ArtifactKinds: []extapi.ArtifactKind{{Kind: "xk", Title: "X", Entry: "renderers/x.html"}}}}}
	if err := m.Register(e); err != nil || e.activated != 1 {
		t.Fatal(err)
	}
	if _, ok := st.Kind("xk"); !ok {
		t.Fatal("kind not registered on activate")
	}
	if err := m.SetEnabled("ext.x", false); err != nil || e.deact != 1 {
		t.Fatal(err)
	}
	if info := m.Extensions()[0]; info.Enabled || info.Active {
		t.Fatalf("%+v", info)
	}
	b, err := os.ReadFile(filepath.Join(os.Getenv("CCE_HOME"), "extensions.json"))
	if err != nil || !strings.Contains(string(b), `"ext.x": false`) {
		t.Fatalf("%s %v", b, err)
	}
	// a fresh manager keeps it disabled and does not activate
	m2 := New(Deps{Artifacts: st})
	e2 := &testExt{man: e.man}
	if err := m2.Register(e2); err != nil || e2.activated != 0 || m2.Extensions()[0].Enabled {
		t.Fatal("disabled state not restored")
	}
	if err := m2.SetEnabled("ext.x", true); err != nil || e2.activated != 1 || !m2.Extensions()[0].Active {
		t.Fatal(err)
	}
	if err := m2.SetEnabled("ext.nope", true); !errors.Is(err, ErrUnknownExt) {
		t.Fatal(err)
	}
	if err := m.Register(&testExt{man: extapi.Manifest{ID: "council"}}); err == nil {
		t.Fatal("bad id accepted")
	}
	if err := m.Register(&testExt{man: e.man}); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestActivateFailureAndPanic(t *testing.T) {
	m, _, _, _, _ := setup(t)
	e := &testExt{man: extapi.Manifest{ID: "ext.p"}, activate: func(extapi.Host) error { panic("act") }}
	if err := m.Register(e); err == nil {
		t.Fatal("panic swallowed")
	}
	if info := m.Extensions()[0]; info.Active || info.Error == "" {
		t.Fatalf("%+v", info)
	}
}

func TestUIStorageSettingsEvents(t *testing.T) {
	m, ui, _, b, _ := setup(t)
	m.d.Settings = fakeSettings{
		"ext.s": map[string]any{"model": "claude:opus", "n": 3},
		"ext.t": "model = \"codex:gpt-5\"\nn = 7\n",
		"ext.j": json.RawMessage(`{"model":"j","n":1}`),
	}
	mk := func(id string) *testExt {
		e := &testExt{man: extapi.Manifest{ID: id, Contributes: extapi.Contributes{
			Panels: []extapi.Panel{{ID: "council.panel"}}, StatusItems: []extapi.StatusItem{{ID: "st"}}}}}
		if err := m.Register(e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	s, tt, j, none := mk("ext.s"), mk("ext.t"), mk("ext.j"), mk("ext.none")
	type cfg struct {
		Model string `json:"model"`
		N     int    `json:"n"`
	}
	for _, c := range []struct {
		e    *testExt
		want cfg
	}{{s, cfg{"claude:opus", 3}}, {tt, cfg{"codex:gpt-5", 7}}, {j, cfg{"j", 1}}, {none, cfg{"keep", 9}}} {
		v := cfg{"keep", 9}
		if err := c.e.host.Settings(&v); err != nil || v != c.want {
			t.Errorf("%s: %+v %v", c.e.man.ID, v, err)
		}
	}
	if err := s.host.UI().Post("council.panel", map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if len(ui.posts) != 1 || ui.posts[0] != `ext.s/council.panel:{"a":1}` {
		t.Fatal(ui.posts)
	}
	if err := s.host.UI().Post("other.panel", 1); err == nil {
		t.Fatal("undeclared view accepted")
	}
	s.host.UI().SetStatus("st", "x")
	s.host.UI().SetStatus("nope", "y")
	if len(ui.stat) != 1 || ui.stat[0] != "ext.s/st=x" {
		t.Fatal(ui.stat)
	}
	dir := s.host.Storage()
	if filepath.Base(dir) != "s" || filepath.Base(filepath.Dir(dir)) != "ext" {
		t.Fatal(dir)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatal("storage not created")
	}
	// events: publish is restricted + stamped; subscriptions die on deactivate
	ch, _ := s.host.Events().Subscribe(model.EvExtension)
	s.host.Events().Publish(model.Event{Kind: model.EvTask})
	ev := <-ch
	if ev.Kind != model.EvExtension || ev.Source != "ext.s" {
		t.Fatalf("%+v", ev)
	}
	_ = b
	_ = m.SetEnabled("ext.s", false)
	if _, ok := <-ch; ok {
		t.Fatal("subscription not closed on deactivate")
	}
	if len(m.Views()) != 3 {
		t.Fatalf("views %d", len(m.Views()))
	}
}
