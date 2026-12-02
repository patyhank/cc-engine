package relay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/ipc"
	"github.com/patyhank/cc-engine/internal/mcp"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

type fakeGUI struct {
	hooks chan ipc.HookRequest
}

func (f *fakeGUI) Hook(ctx context.Context, r ipc.HookRequest) (json.RawMessage, error) {
	f.hooks <- r
	if r.Event == "PreToolUse" {
		return json.RawMessage(`{"decision":"block","reason":"no"}`), nil
	}
	return nil, nil
}
func (f *fakeGUI) MCPTools(ctx context.Context, s string) ([]ipc.Tool, error) {
	return []ipc.Tool{{Name: "echo-" + s, Description: "x", InputSchema: json.RawMessage(`{"type":"object"}`)}}, nil
}
func (f *fakeGUI) MCPCall(ctx context.Context, r ipc.CallRequest) (ipc.CallResult, error) {
	return ipc.CallResult{Content: []ipc.Content{{Type: "text", Text: r.Session + "/" + r.Name + string(r.Arguments)}}}, nil
}

func startGUIFake(t *testing.T) *fakeGUI {
	t.Helper()
	f := &fakeGUI{hooks: make(chan ipc.HookRequest, 8)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = ipc.Serve(ctx, f); close(done) }()
	for i := 0; !ipc.IsRunning(); i++ {
		if i > 250 {
			t.Fatal("fake GUI did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() { cancel(); <-done })
	return f
}

func TestHookInboxFallback(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	var out bytes.Buffer
	raw := `{"session_id":"abc","cwd":"/w","tool_name":"Bash"}`
	if err := runHook([]string{"claude", "PostToolUse", "--session", "s-9"}, strings.NewReader(raw), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected stdout %q", out.String())
	}
	b, err := os.ReadFile(paths.Inbox())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 1 {
		t.Fatalf("lines: %q", b)
	}
	var ev model.Event
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
		t.Fatal(err)
	}
	var he model.HookEvent
	_ = json.Unmarshal(ev.Data, &he)
	if ev.Kind != model.EvHook || ev.Session != "s-9" || ev.Source != "hook:claude" || he.Name != "PostToolUse" || he.Tool != "Bash" || he.AgentRef != "abc" {
		t.Fatalf("ev=%+v he=%+v", ev, he)
	}
	// A second event appends.
	_ = runHook([]string{"codex", "Stop"}, strings.NewReader("garbage"), &out)
	b, _ = os.ReadFile(paths.Inbox())
	if n := strings.Count(string(b), "\n"); n != 2 {
		t.Fatalf("want 2 lines, got %d", n)
	}
}

func TestHookForwardAndBlock(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	f := startGUIFake(t)
	var out bytes.Buffer
	if err := runHook([]string{"claude", "PreToolUse", "--session=s1"}, strings.NewReader(`{"tool_name":"Bash"}`), &out); err != nil {
		t.Fatal(err)
	}
	r := <-f.hooks
	if r.Agent != "claude" || r.Event != "PreToolUse" || r.Session != "s1" || string(r.Payload) != `{"tool_name":"Bash"}` {
		t.Fatalf("%+v", r)
	}
	if strings.TrimSpace(out.String()) != `{"decision":"block","reason":"no"}` {
		t.Fatalf("stdout %q", out.String())
	}
	out.Reset()
	_ = runHook([]string{"claude", "Stop"}, strings.NewReader(`{}`), &out)
	if out.Len() != 0 {
		t.Fatalf("no result must print nothing: %q", out.String())
	}
	if _, err := os.Stat(paths.Inbox()); err == nil {
		t.Fatal("inbox must stay untouched when the GUI answers")
	}
}

func TestMCPForward(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	startGUIFake(t)
	pr, pw := io.Pipe()
	var out bytes.Buffer
	ow := &syncBuf{b: &out}
	done := make(chan error, 1)
	go func() { done <- runMCP(context.Background(), "s7", pr, ow) }()
	io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
	io.WriteString(pw, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"delegate","arguments":{"a":1}}}`+"\n")
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(strings.NewReader(out.String()))
	got := map[float64]map[string]any{}
	for sc.Scan() {
		var m map[string]any
		_ = json.Unmarshal(sc.Bytes(), &m)
		got[m["id"].(float64)] = m
	}
	tools := got[1]["result"].(map[string]any)["tools"].([]any)
	if tools[0].(map[string]any)["name"] != "echo-s7" {
		t.Fatalf("tools %v", got[1])
	}
	txt := got[2]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
	if txt != `s7/delegate{"a":1}` {
		t.Fatalf("call %v", got[2])
	}
}

func TestMCPLaunchesGUI(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	launched := 0
	var cancel context.CancelFunc
	var gui *fakeGUI
	oldLaunch, oldWait := launchGUI, launchWait
	defer func() { launchGUI, launchWait = oldLaunch, oldWait }()
	launchWait = 5 * time.Second
	launchGUI = func() error {
		launched++
		gui = &fakeGUI{hooks: make(chan ipc.HookRequest, 1)}
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		go func() { _ = ipc.Serve(ctx, gui) }()
		return nil
	}
	g := &guiConn{}
	c, err := g.get(context.Background())
	if err != nil || c == nil {
		t.Fatal(err)
	}
	defer cancel()
	defer c.Close()
	if launched != 1 {
		t.Fatalf("launched %d times", launched)
	}
}

func TestMCPNoGUIReportsError(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	oldLaunch, oldWait := launchGUI, launchWait
	defer func() { launchGUI, launchWait = oldLaunch, oldWait }()
	launchWait = 300 * time.Millisecond
	launchGUI = func() error { return nil } // never comes up
	pr, pw := io.Pipe()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- runMCP(context.Background(), "s", pr, &syncBuf{b: &out}) }()
	io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`+"\n")
	io.WriteString(pw, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"delegate"}}`+"\n")
	pw.Close()
	<-done
	if !strings.Contains(out.String(), `"isError":true`) || !strings.Contains(out.String(), "protocolVersion") {
		t.Fatalf("out %s", out.String())
	}
	_ = mcp.ProtocolVersion
}

func TestParseArgs(t *testing.T) {
	pos, s := parseArgs([]string{"claude", "--session", "x", "Stop"})
	if len(pos) != 2 || pos[1] != "Stop" || s != "x" {
		t.Fatal(pos, s)
	}
}

type syncBuf struct{ b *bytes.Buffer }

func (s *syncBuf) Write(p []byte) (int, error) { return s.b.Write(p) }
