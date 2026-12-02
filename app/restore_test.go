package app

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

type recAgents struct {
	fallbackAgents
	mu   sync.Mutex
	reqs []core.LaunchRequest
}

func (r *recAgents) Launch(ctx context.Context, req core.LaunchRequest) (core.LaunchPlan, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	return r.fallbackAgents.Launch(ctx, req)
}

func (r *recAgents) last() core.LaunchRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reqs[len(r.reqs)-1]
}

func (r *recAgents) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}

type launched struct {
	mu    sync.Mutex
	specs []termSpec
}

func (l *launched) factory(s termSpec) (ptyConn, error) {
	l.mu.Lock()
	l.specs = append(l.specs, s)
	l.mu.Unlock()
	return &fakeTerm{}, nil
}

func (l *launched) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.specs)
}

func newRestoreServices(t *testing.T) (*Services, *recAgents, *launched) {
	t.Helper()
	ra, l := &recAgents{}, &launched{}
	svc, err := Wire(Deps{Agents: ra}, l.factory)
	if err != nil {
		t.Fatal(err)
	}
	return svc, ra, l
}

func okEnv() restoreEnv {
	return restoreEnv{
		hasProject: func(id model.ID) bool { return id != "gone" },
		dirExists:  func(p string) bool { return p != "missing" },
		fileExists: func(p string) bool { return p != "nofile" },
	}
}

func TestPlanRestore(t *testing.T) {
	st := savedState{Tabs: []savedTab{
		{ID: "a", Agent: model.AgentClaude, Project: "p", Folder: "f", Dir: "f", AgentRef: "c1", Transcript: "t.jsonl"},
		{ID: "b", Agent: model.AgentClaude, Project: "p", Folder: "f", Dir: "f", AgentRef: "c2", Transcript: "nofile"}, // never persisted
		{ID: "c", Agent: model.AgentCodex, Project: "p", Folder: "f", Dir: "f", AgentRef: "th1"},
		{ID: "d", Agent: model.AgentGrok, Project: "p", Folder: "f", Dir: "f", AgentRef: "acp1"},
		{ID: "e", Agent: model.AgentClaude, Project: "p", Folder: "f", Dir: "missing", Worktree: "w", Branch: "fix/x"},
		{ID: "f", Agent: model.AgentClaude, Project: "p", Folder: "missing", Dir: "missing"},
		{ID: "g", Agent: model.AgentClaude, Project: "gone", Folder: "f", Dir: "f"},
		{ID: "h", Agent: model.AgentClaude, Project: "p", Folder: "f", Dir: "f"}, // no conversation yet
	}}
	got := planRestore(st, okEnv())
	byID := map[model.ID]restoreItem{}
	for _, it := range got {
		byID[it.Tab.ID] = it
	}
	if len(got) != 6 {
		t.Fatalf("restored %d tabs, want 6 (f and g dropped)", len(got))
	}
	for id, want := range map[model.ID]string{"a": "c1", "b": "", "c": "th1", "d": "acp1", "e": "", "h": ""} {
		if r := byID[id].Req.Resume; r != want {
			t.Errorf("tab %s resume = %q, want %q", id, r, want)
		}
	}
	e := byID["e"]
	if e.Req.Dir != "f" || e.Req.Worktree != "" || e.Req.Branch != "" || e.Notice == "" {
		t.Errorf("vanished worktree: %+v", e)
	}
	if got[0].Tab.ID != "a" || got[5].Tab.ID != "h" {
		t.Errorf("order not kept: %v", got)
	}
}

func TestSnapshotSkipsEnded(t *testing.T) {
	st := snapshotState([]model.Session{
		{ID: "a", Agent: model.AgentClaude, State: model.StateWorking},
		{ID: "b", Agent: model.AgentGrok, State: model.StateDone},
		{ID: "c", Agent: model.AgentGrok, State: model.StateIdle},
	}, "c")
	if len(st.Tabs) != 2 || st.Active != "c" || st.Tabs[1].Protocol != "acp" || st.Tabs[0].Protocol != "pty" {
		t.Fatalf("snapshot = %+v", st)
	}
}

func TestPersistAndRestore(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	svc, _, l := newRestoreServices(t)
	dir := t.TempDir()
	p, err := svc.Projects.Create("proj", dir)
	if err != nil {
		t.Fatal(err)
	}
	path := sessionsPath()
	svc.Sessions.EnablePersist(path)
	ctx := context.Background()
	s1, _ := svc.Sessions.Open(ctx, core.OpenRequest{Project: p.ID, Folder: dir, Dir: dir, Agent: model.AgentClaude, Title: "一號"})
	s2, _ := svc.Sessions.Open(ctx, core.OpenRequest{Project: p.ID, Folder: dir, Dir: dir, Agent: model.AgentCodex, Title: "二號"})
	svc.Sessions.HandleHook(model.Event{Kind: model.EvHook, Session: s2.ID, Data: mustJSON(model.HookEvent{Agent: model.AgentCodex, Name: "Stop", AgentRef: "thread-9"})})
	svc.Sessions.SetActive(s2.ID)

	st := loadSavedState(path)
	if len(st.Tabs) != 2 || st.Active != s2.ID || st.Tabs[1].AgentRef != "thread-9" || st.Tabs[0].Title != "一號" {
		t.Fatalf("persisted = %+v", st)
	}

	// Quitting closes every tab but keeps the file.
	svc.Sessions.CloseAll()
	if got := loadSavedState(path); len(got.Tabs) != 2 {
		t.Fatalf("CloseAll rewrote sessions.json: %+v", got)
	}

	// Next launch: nothing starts until a tab is woken.
	svc2, ra2, l2 := newRestoreServices(t)
	svc2.Projects = svc.Projects
	items := planRestore(loadSavedState(path), realRestoreEnv(func(id model.ID) bool { _, ok := svc.Projects.Get(id); return ok }))
	for _, it := range items {
		svc2.Sessions.AddDormant(it)
	}
	svc2.Sessions.EnablePersist(path)
	if l2.count() != 0 || ra2.count() != 0 || len(svc2.Sessions.List()) != 2 {
		t.Fatalf("lazy restore started agents: launches=%d tabs=%d", l2.count(), len(svc2.Sessions.List()))
	}
	if !svc2.Sessions.IsDormant(s2.ID) || svc2.Sessions.BusyCount() != 0 {
		t.Fatal("restored tab should be dormant")
	}
	if got := loadSavedState(path); len(got.Tabs) != 2 || got.Tabs[1].AgentRef != "thread-9" {
		t.Fatalf("dormant tabs lost their conversation id: %+v", got)
	}
	if err := svc2.Sessions.Wake(ctx, s2.ID); err != nil {
		t.Fatal(err)
	}
	if lr := ra2.last(); lr.Resume != "thread-9" || lr.Session != s2.ID || lr.Agent != model.AgentCodex {
		t.Fatalf("wake launch = %+v", lr)
	}
	if svc2.Sessions.IsDormant(s2.ID) || !svc2.Sessions.IsDormant(s1.ID) || l2.count() != 1 {
		t.Fatal("only the woken tab should run")
	}
	ids := []model.ID{}
	for _, s := range svc2.Sessions.List() {
		ids = append(ids, s.ID)
	}
	if ids[0] != s1.ID || ids[1] != s2.ID {
		t.Fatalf("tab order changed: %v", ids)
	}
	_ = l
}

func TestResumeFailureFallsBackToFresh(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	svc, ra, l := newRestoreServices(t)
	dir := t.TempDir()
	p, _ := svc.Projects.Create("proj", dir)
	var notices []string
	var nm sync.Mutex
	svc.Sessions.onNotice = func(s string) { nm.Lock(); notices = append(notices, s); nm.Unlock() }
	s, err := svc.Sessions.Open(context.Background(), core.OpenRequest{Project: p.ID, Folder: dir, Dir: dir, Agent: model.AgentClaude, Resume: "dead"})
	if err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	spec := l.specs[0]
	l.mu.Unlock()
	spec.OnExit(1) // claude: "No conversation found"
	deadline := time.Now().Add(2 * time.Second)
	for ra.count() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ra.count() != 2 {
		t.Fatalf("no fresh relaunch (launches %d)", ra.count())
	}
	if lr := ra.last(); lr.Resume != "" || lr.Session != s.ID {
		t.Fatalf("fresh launch = %+v", lr)
	}
	time.Sleep(50 * time.Millisecond)
	got, _ := svc.Sessions.Get(s.ID)
	if got.State == model.StateError || got.State == model.StateDone {
		t.Fatalf("tab marked ended: %v", got.State)
	}
	nm.Lock()
	defer nm.Unlock()
	if len(notices) != 1 {
		t.Fatalf("notices = %v", notices)
	}
}

func TestBusyCount(t *testing.T) {
	svc, ft := newTestServices(t)
	_ = ft
	s := openTest(t, svc)
	if svc.Sessions.BusyCount() != 0 {
		t.Fatal("idle session counted busy")
	}
	svc.Sessions.SetState(s.ID, model.StateWorking)
	if svc.Sessions.BusyCount() != 1 {
		t.Fatal("working session not counted")
	}
	svc.Sessions.SetState(s.ID, model.StateBlocked)
	if svc.Sessions.BusyCount() != 0 {
		t.Fatal("blocked is waiting for the user, not mid-turn")
	}
}

func TestSessionStoreAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "sessions.json")
	s := &sessionStore{path: path}
	s.save(savedState{Version: 1, Tabs: []savedTab{{ID: "x", Agent: model.AgentClaude}}})
	if _, err := os.Stat(path + ".tmp"); err == nil {
		t.Fatal("temp file left behind")
	}
	if got := loadSavedState(path); len(got.Tabs) != 1 || got.Tabs[0].ID != "x" {
		t.Fatalf("got %+v", got)
	}
}
