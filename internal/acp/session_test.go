package acp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/bus"
	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/transcript"
	"github.com/patyhank/cc-engine/pkg/model"
)

type harness struct {
	t      *testing.T
	s      *Session
	agent  *fakeAgent
	out    *transcript.Store
	bus    *bus.Bus
	dir    string
	smu    sync.Mutex
	states []model.SessionState
	events <-chan model.Event
}

func newHarness(t *testing.T, mod func(*Options, *core.LaunchPlan)) *harness {
	t.Helper()
	h := &harness{t: t, agent: newFakeAgent(), bus: bus.New(), dir: t.TempDir()}
	h.out = transcript.New(h.bus)
	h.events, _ = h.bus.Subscribe(model.EvACP, model.EvACPUsage, model.EvApproval)
	opts := Options{Session: "s-test", Agent: model.AgentOpenCode, Output: h.out, Bus: h.bus, Version: "test",
		OnState: func(st model.SessionState) { h.smu.Lock(); h.states = append(h.states, st); h.smu.Unlock() }}
	plan := core.LaunchPlan{Dir: h.dir, Protocol: "acp", ACP: &core.ACPSpec{Session: "s-test", Model: "m1",
		MCP: []core.MCPServer{{Name: "cc-engine", Command: "C:/cce.exe", Args: []string{"mcp", "--session", "s-test"}, Env: map[string]string{"CCE_SESSION": "s-test"}}}}}
	if mod != nil {
		mod(&opts, &plan)
	}
	h.s = NewSession(opts)
	ar, aw := io.Pipe() // agent -> client
	cr, cw := io.Pipe() // client -> agent
	go h.agent.serve(cr, aw)
	t.Cleanup(func() { h.s.Close(); _ = cw.Close(); _ = aw.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := h.s.StartIO(ctx, ar, cw, plan); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) wait(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("timeout waiting for %s; state=%+v", what, h.s.State())
}

func (h *harness) idle() {
	h.t.Helper()
	h.wait("idle", func() bool { s := h.s.State(); return !s.Turn && s.State == model.StateIdle })
}

func (h *harness) items() []model.OutputItem { return h.out.List("s-test", 0) }

func (h *harness) kinds(k model.OutputKind) []model.OutputItem {
	var out []model.OutputItem
	for _, it := range h.items() {
		if it.Kind == k {
			out = append(out, it)
		}
	}
	return out
}

func TestInitializeAndNewSession(t *testing.T) {
	h := newHarness(t, nil)
	var init InitializeRequest
	if err := json.Unmarshal(h.agent.initReq, &init); err != nil {
		t.Fatal(err)
	}
	if init.ProtocolVersion != 1 || !init.ClientCapabilities.FS.ReadTextFile || !init.ClientCapabilities.FS.WriteTextFile || !init.ClientCapabilities.Terminal {
		t.Fatalf("client capabilities: %+v", init)
	}
	var nr struct {
		Cwd        string `json:"cwd"`
		McpServers []struct {
			Name    string        `json:"name"`
			Command string        `json:"command"`
			Args    []string      `json:"args"`
			Env     []EnvVariable `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(h.agent.newReq, &nr); err != nil {
		t.Fatal(err)
	}
	if nr.Cwd != h.dir || len(nr.McpServers) != 1 || nr.McpServers[0].Name != "cc-engine" ||
		nr.McpServers[0].Args[2] != "s-test" || nr.McpServers[0].Env[0].Name != "CCE_SESSION" {
		t.Fatalf("session/new: %s", h.agent.newReq)
	}
	st := h.s.State()
	if st.AgentRef != "sess-1" || st.Mode != "default" || len(st.Modes) != 2 || st.Model != "m1" || len(st.Models) != 2 || st.AgentName != "Fake Agent" || !st.Images {
		t.Fatalf("state: %+v", st)
	}
}

func TestModelAppliedThroughConfig(t *testing.T) {
	h := newHarness(t, func(_ *Options, p *core.LaunchPlan) { p.ACP.Model = "m2" })
	if got := h.s.State().Model; got != "m2" {
		t.Fatalf("model %q", got)
	}
	if err := h.s.SetMode(context.Background(), "plan"); err != nil || h.s.State().Mode != "plan" {
		t.Fatalf("mode: %v %v", err, h.s.State().Mode)
	}
}

func TestPromptStreamsInPlace(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.s.Prompt("hello", nil, nil, false); err != nil {
		t.Fatal(err)
	}
	h.idle()
	us := h.kinds(model.OutUser)
	as := h.kinds(model.OutAssistant)
	if len(us) != 1 || us[0].Text != "hello" {
		t.Fatalf("user items %+v", us)
	}
	if len(as) != 1 || as[0].Text != "Hello" {
		t.Fatalf("chunks must accumulate into ONE item: %+v", as)
	}
	st := h.s.State()
	if len(st.Commands) != 2 || st.Commands[1].Hint != "what to review" {
		t.Fatalf("commands %+v", st.Commands)
	}
	if h.s.LastText() != "Hello" || h.s.LastStop() != StopEndTurn {
		t.Fatalf("last %q %q", h.s.LastText(), h.s.LastStop())
	}
	h.smu.Lock()
	defer h.smu.Unlock()
	if len(h.states) != 2 || h.states[0] != model.StateWorking || h.states[1] != model.StateIdle {
		t.Fatalf("states %v", h.states)
	}
}

func TestUsageEvent(t *testing.T) {
	h := newHarness(t, nil)
	_ = h.s.Prompt("usage", nil, nil, false)
	h.idle()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-h.events:
			if ev.Kind != model.EvACPUsage {
				continue
			}
			var u model.Usage
			_ = json.Unmarshal(ev.Data, &u)
			if u.Used != 1200 || u.Size != 200000 || u.Currency != "USD" {
				t.Fatalf("usage %+v", u)
			}
			if h.s.State().Usage == nil {
				t.Fatal("usage missing from state")
			}
			return
		case <-deadline:
			t.Fatal("no usage event")
		}
	}
}

func TestToolsFSAndTerminal(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CCE_OUTSIDE", filepath.Join(t.TempDir(), "secret.txt"))
	_ = os.WriteFile(os.Getenv("CCE_OUTSIDE"), []byte("secret"), 0o600)
	h := newHarness(t, func(_ *Options, p *core.LaunchPlan) { p.Dir = dir })
	f := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(f, []byte("one\ntwo\n"), 0o644)
	if err := h.s.Prompt("tool "+f, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	h.idle()
	if b, _ := os.ReadFile(f); string(b) != "ONE\nTWO\n" {
		t.Fatalf("file not written: %q", b)
	}
	if !strings.Contains(h.agent.readErr, "outside the project folders") {
		t.Fatalf("read outside root must be refused: %q", h.agent.readErr)
	}
	tools := h.kinds(model.OutTool)
	if len(tools) != 1 {
		t.Fatalf("one tool item expected (updated in place): %+v", tools)
	}
	tc := tools[0].Tool
	if tc.Name != "edit" || tc.Status != "ok" || tc.Summary != "a.txt · +2 −2" {
		t.Fatalf("tool %+v", tc)
	}
	as := h.kinds(model.OutAssistant)
	if len(as) != 1 || !strings.Contains(as[0].Text, "exit=0 out=hi from terminal") {
		t.Fatalf("terminal result %+v", as)
	}
	if runtime.GOOS != "" && !strings.Contains(string(tools[0].Data), "terminal") && !strings.Contains(string(tools[0].Data), "diffs") {
		t.Fatalf("tool data %s", tools[0].Data)
	}
}

func TestPermissionRoundTrip(t *testing.T) {
	for _, tc := range []struct{ name, pick, want string }{
		{"allow", "allow", "selected:allow"},
		{"reject", "reject", "selected:reject"},
		{"decline", "", "cancelled:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			_ = h.s.Prompt("perm", nil, nil, false)
			h.wait("blocked", func() bool { return h.s.State().State == model.StateBlocked })
			st := h.s.State()
			if len(st.Pending) != 1 || len(st.Pending[0].Options) != 3 || st.Pending[0].Title != "rm -rf build" {
				t.Fatalf("pending %+v", st.Pending)
			}
			// the card is part of the conversation
			var card model.OutputItem
			for _, it := range h.kinds(model.OutNotice) {
				if it.Source == "permission" {
					card = it
				}
			}
			if !strings.Contains(string(card.Data), `"status":"pending"`) {
				t.Fatalf("card %s", card.Data)
			}
			if err := h.s.Respond("nope", "allow"); err == nil {
				t.Fatal("unknown request must fail")
			}
			if err := h.s.Respond(st.Pending[0].ID, "bogus"); err == nil {
				t.Fatal("unknown option must fail")
			}
			if err := h.s.Respond(st.Pending[0].ID, tc.pick); err != nil {
				t.Fatal(err)
			}
			h.idle()
			h.agent.mu.Lock()
			got := h.agent.outcome
			h.agent.mu.Unlock()
			if got != tc.want {
				t.Fatalf("outcome %q want %q", got, tc.want)
			}
			for _, it := range h.kinds(model.OutNotice) {
				if it.Source == "permission" && strings.Contains(string(it.Data), `"status":"pending"`) {
					t.Fatalf("card must be resolved: %s", it.Data)
				}
			}
			if len(h.s.State().Pending) != 0 {
				t.Fatal("pending must be empty")
			}
		})
	}
}

func TestCancelWhileBlockedAnswersPermission(t *testing.T) {
	h := newHarness(t, nil)
	_ = h.s.Prompt("perm", nil, nil, false)
	h.wait("blocked", func() bool { return h.s.State().State == model.StateBlocked })
	_ = h.s.Cancel()
	h.idle()
	h.agent.mu.Lock()
	defer h.agent.mu.Unlock()
	if h.agent.outcome != "cancelled:" {
		t.Fatalf("outcome %q", h.agent.outcome)
	}
}

func TestAutoApprove(t *testing.T) {
	h := newHarness(t, func(o *Options, _ *core.LaunchPlan) { o.AutoApprove = true })
	_ = h.s.Prompt("perm", nil, nil, false)
	h.idle()
	if h.agent.outcome != "selected:allow" {
		t.Fatalf("outcome %q", h.agent.outcome)
	}
}

func TestCancelTurn(t *testing.T) {
	h := newHarness(t, nil)
	_ = h.s.Prompt("block", nil, nil, false)
	h.wait("streaming", func() bool {
		as := h.kinds(model.OutAssistant)
		return len(as) == 1 && as[0].Text == "working"
	})
	if err := h.s.Cancel(); err != nil {
		t.Fatal(err)
	}
	h.idle()
	if h.s.LastStop() != StopCancelled {
		t.Fatalf("stop %q", h.s.LastStop())
	}
}

func TestQueueAndInterrupt(t *testing.T) {
	h := newHarness(t, nil)
	_ = h.s.Prompt("block", nil, nil, false)
	h.wait("first turn sent", func() bool { return len(h.kinds(model.OutUser)) == 1 })
	if err := h.s.Prompt("hello", nil, nil, false); err != nil {
		t.Fatal(err)
	}
	if st := h.s.State(); st.Queued != 1 || st.Queue[0] != "hello" {
		t.Fatalf("queued: %+v", st)
	}
	if n := len(h.kinds(model.OutUser)); n != 1 {
		t.Fatalf("queued draft must not be shown as sent yet: %d user items", n)
	}
	h.agent.release() // first turn ends, the queued one runs
	h.wait("both done", func() bool { return len(h.kinds(model.OutUser)) == 2 && !h.s.State().Turn })
	h.idle()
	if h.s.State().Queued != 0 {
		t.Fatal("queue must be empty")
	}

	// interrupt: cancel the running turn, then run the new prompt
	_ = h.s.Prompt("block", nil, nil, false)
	h.wait("working again", func() bool { return len(h.kinds(model.OutUser)) == 3 })
	_ = h.s.Prompt("hello", nil, nil, true)
	h.wait("interrupt processed", func() bool { return len(h.kinds(model.OutUser)) == 4 && !h.s.State().Turn })
	h.idle()
	h.agent.mu.Lock()
	defer h.agent.mu.Unlock()
	if h.agent.cancels != 1 {
		t.Fatalf("expected exactly one session/cancel, got %d", h.agent.cancels)
	}
}

func TestCancelDropsDrafts(t *testing.T) {
	h := newHarness(t, nil)
	_ = h.s.Prompt("block", nil, nil, false)
	h.wait("working", func() bool { return h.s.State().Turn })
	_ = h.s.Prompt("hello", nil, nil, false)
	_ = h.s.Cancel()
	h.idle()
	if n := len(h.kinds(model.OutUser)); n != 1 {
		t.Fatalf("draft must be dropped by Esc, got %d user items", n)
	}
}

func TestAttachments(t *testing.T) {
	h := newHarness(t, nil)
	img := filepath.Join(t.TempDir(), "shot.png")
	_ = os.WriteFile(img, []byte("\x89PNG-fake"), 0o600)
	file := filepath.Join(h.dir, "main.go")
	if err := h.s.Prompt("look", []string{img}, []string{file}, false); err != nil {
		t.Fatal(err)
	}
	h.idle()
	var req PromptRequest
	h.agent.mu.Lock()
	_ = json.Unmarshal(h.agent.prompts[0], &req)
	h.agent.mu.Unlock()
	if len(req.Prompt) != 3 || req.Prompt[0].Type != "text" || req.Prompt[1].Type != "image" || req.Prompt[1].MimeType != "image/png" || req.Prompt[1].Data == "" ||
		req.Prompt[2].Type != "resource_link" || !strings.HasPrefix(req.Prompt[2].URI, "file:///") || req.Prompt[2].Name != "main.go" {
		t.Fatalf("blocks %+v", req.Prompt)
	}
	if !strings.Contains(h.kinds(model.OutUser)[0].Text, "shot.png") {
		t.Fatalf("user item should list attachments: %q", h.kinds(model.OutUser)[0].Text)
	}
}

func TestLoadSessionReplay(t *testing.T) {
	h := newHarness(t, func(_ *Options, p *core.LaunchPlan) { p.ACP.Resume = "sess-1" })
	us, as := h.kinds(model.OutUser), h.kinds(model.OutAssistant)
	if len(us) != 1 || us[0].Text != "old question" || len(as) != 1 || as[0].Text != "old answer" {
		t.Fatalf("replay: %+v %+v", us, as)
	}
}

func TestInitialPrompt(t *testing.T) {
	h := newHarness(t, func(_ *Options, p *core.LaunchPlan) { p.ACP.Prompt = "hello" })
	h.idle()
	h.wait("first prompt answered", func() bool { return h.s.LastText() == "Hello" })
}

func TestCloseIsIdempotent(t *testing.T) {
	h := newHarness(t, nil)
	h.s.Close()
	h.s.Close()
	if err := h.s.Prompt("hello", nil, nil, false); err == nil {
		t.Fatal("prompt after close must fail")
	}
}

// ---------------------------------------------------------------- subprocess

func fakePlan(t *testing.T, prompt string) core.LaunchPlan {
	return core.LaunchPlan{
		Argv: []string{os.Args[0], "-test.run=^$"}, Dir: t.TempDir(), Env: []string{"CCE_FAKE_ACP=1"},
		Protocol: "acp", ACP: &core.ACPSpec{Session: "s-proc", Prompt: prompt},
	}
}

func TestSubprocessLifecycle(t *testing.T) {
	out := transcript.New(nil)
	s := NewSession(Options{Session: "s-proc", Output: out})
	if err := s.Start(context.Background(), fakePlan(t, "hello")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.LastText() != "Hello" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if s.LastText() != "Hello" {
		t.Fatalf("no answer; stderr=%q", s.Stderr(5))
	}
	if !strings.Contains(s.Stderr(5), "fake agent booted") {
		t.Fatalf("stderr not captured: %q", s.Stderr(5))
	}
	s.Close()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not closed")
	}
}

func TestSubprocessCrash(t *testing.T) {
	out := transcript.New(nil)
	exit := make(chan int, 1)
	var last atomic.Value
	s := NewSession(Options{Session: "s-proc", Output: out, OnExit: func(c int) { exit <- c }, OnState: func(st model.SessionState) { last.Store(st) }})
	if err := s.Start(context.Background(), fakePlan(t, "")); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_ = s.Prompt("crash", nil, nil, false)
	select {
	case c := <-exit:
		if c != 3 {
			t.Fatalf("exit code %d", c)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no exit")
	}
	time.Sleep(50 * time.Millisecond)
	if got, _ := last.Load().(model.SessionState); got != model.StateError {
		t.Fatalf("state %v", got)
	}
	var found bool
	for _, it := range out.List("s-proc", 0) {
		if it.Kind == model.OutNotice && it.Source == "error" && strings.Contains(it.Text, "fatal: boom") {
			found = true
		}
	}
	if !found {
		t.Fatalf("error notice with stderr tail missing: %+v", out.List("s-proc", 0))
	}
}

func TestStartFailsForMissingBinary(t *testing.T) {
	s := NewSession(Options{Session: "s-x"})
	err := s.Start(context.Background(), core.LaunchPlan{Argv: []string{filepath.Join(t.TempDir(), "nope.exe")}})
	if err == nil {
		t.Fatal("expected error")
	}
}
