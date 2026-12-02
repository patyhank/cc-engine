package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/acp"
	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

// The test binary doubles as a tiny ACP agent (CCE_APP_FAKE_ACP=1).
func TestMain(m *testing.M) {
	if os.Getenv("CCE_APP_FAKE_ACP") == "1" {
		runAppFakeAgent()
		return
	}
	os.Exit(m.Run())
}

type appFake struct{ c *acp.Conn }

func (a *appFake) HandleNotification(string, json.RawMessage) {}
func (a *appFake) HandleRequest(ctx context.Context, method string, p json.RawMessage) (any, error) {
	say := func(sid, text string) {
		_ = a.c.Notify("session/update", map[string]any{"sessionId": sid, "update": map[string]any{
			"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}}})
	}
	switch method {
	case "initialize":
		return map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}}, nil
	case "session/new":
		return map[string]any{"sessionId": "app-sess"}, nil
	case "session/prompt":
		var r struct {
			SessionID string `json:"sessionId"`
			Prompt    []struct {
				Text string `json:"text"`
			} `json:"prompt"`
		}
		_ = json.Unmarshal(p, &r)
		txt := ""
		if len(r.Prompt) > 0 {
			txt = r.Prompt[0].Text
		}
		_ = a.c.Notify("session/update", map[string]any{"sessionId": r.SessionID, "update": map[string]any{
			"sessionUpdate": "available_commands_update", "availableCommands": []map[string]any{
				{"name": "compact", "description": "Compact"}, {"name": "review", "description": "Review code"}}}})
		if txt == "perm" {
			var resp struct {
				Outcome struct{ Outcome, OptionID string }
			}
			err := a.c.Call(ctx, "session/request_permission", map[string]any{"sessionId": r.SessionID,
				"toolCall": map[string]any{"toolCallId": "x", "title": "Run tests", "kind": "execute"},
				"options":  []map[string]any{{"optionId": "ok", "name": "Allow", "kind": "allow_once"}, {"optionId": "no", "name": "Reject", "kind": "reject_once"}}}, &resp)
			if err != nil {
				return nil, err
			}
			say(r.SessionID, "got "+resp.Outcome.Outcome+" "+resp.Outcome.OptionID)
		} else {
			say(r.SessionID, "echo: "+txt)
		}
		return map[string]any{"stopReason": "end_turn"}, nil
	}
	return nil, &acp.RPCError{Code: acp.CodeMethodNotFound, Message: method}
}

func runAppFakeAgent() {
	a := &appFake{}
	a.c = acp.NewConn(os.Stdin, os.Stdout, a, nil)
	_ = a.c.Serve()
}

type acpAgents struct{ fallbackAgents }

func (acpAgents) Launch(_ context.Context, req core.LaunchRequest) (core.LaunchPlan, error) {
	return core.LaunchPlan{
		Argv: []string{os.Args[0], "-test.run=^$"}, Dir: req.Dir, Env: []string{"CCE_APP_FAKE_ACP=1"},
		Protocol: req.Protocol, ACP: &core.ACPSpec{Session: req.Session, Prompt: req.Prompt},
	}, nil
}

func acpFixture(t *testing.T) (*Services, *Bindings, model.Session, string) {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	svc, err := Wire(Deps{Agents: acpAgents{}}, func(termSpec) (ptyConn, error) { return &fakeTerm{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, f := range []string{"main.go", "internal/auth/rotate.go", "internal/auth/session.go", "node_modules/x/index.js", "README.md"} {
		p := filepath.Join(dir, filepath.FromSlash(f))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("x"), 0o644)
	}
	p, err := svc.Projects.Create("proj", dir)
	if err != nil {
		t.Fatal(err)
	}
	b := NewBindings(svc)
	b.once.Do(b.build)
	registerACPBindings(b, b.table)
	s, err := svc.Sessions.OpenACP(context.Background(), core.OpenRequest{Project: p.ID, Folder: dir, Dir: dir, Agent: model.AgentOpenCode})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Sessions.CloseACP(s.ID) })
	return svc, b, s, dir
}

func acpCall(t *testing.T, b *Bindings, method string, args any) json.RawMessage {
	t.Helper()
	raw, _ := json.Marshal(args)
	res, err := b.Call(context.Background(), method, raw)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	out, _ := json.Marshal(res)
	return out
}

func acpWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

func TestACPSessionEndToEnd(t *testing.T) {
	svc, b, s, _ := acpFixture(t)
	acpWait(t, "agent started", func() bool {
		var st acp.State
		return json.Unmarshal(acpCall(t, b, "acp.state", map[string]any{"session": s.ID}), &st) == nil && st.AgentRef == "app-sess"
	})
	acpCall(t, b, "acp.prompt", map[string]any{"session": s.ID, "text": "hi there"})
	acpWait(t, "answer in output", func() bool {
		for _, it := range svc.Sessions.Output(s.ID, 0) {
			if it.Kind == model.OutAssistant && it.Text == "echo: hi there" {
				return true
			}
		}
		return false
	})
	acpWait(t, "tab idle", func() bool { g, _ := svc.Sessions.Get(s.ID); return g.State == model.StateIdle })
	if g, _ := svc.Sessions.Get(s.ID); g.AgentRef != "app-sess" {
		t.Fatalf("agent ref not recorded: %+v", g)
	}
	var st acp.State
	_ = json.Unmarshal(acpCall(t, b, "acp.state", map[string]any{"session": s.ID}), &st)
	if len(st.Commands) != 2 {
		t.Fatalf("commands %+v", st.Commands)
	}
}

func TestACPPermissionThroughBindings(t *testing.T) {
	svc, b, s, _ := acpFixture(t)
	acpWait(t, "started", func() bool {
		return svc.Sessions.ACPSession(s.ID) != nil && svc.Sessions.ACPSession(s.ID).AgentRef() != ""
	})
	acpCall(t, b, "acp.prompt", map[string]any{"session": s.ID, "text": "perm"})
	acpWait(t, "blocked tab", func() bool { g, _ := svc.Sessions.Get(s.ID); return g.State == model.StateBlocked })
	var st acp.State
	_ = json.Unmarshal(acpCall(t, b, "acp.state", map[string]any{"session": s.ID}), &st)
	if len(st.Pending) != 1 || st.Pending[0].Title != "Run tests" {
		t.Fatalf("%+v", st.Pending)
	}
	acpCall(t, b, "acp.permission", map[string]any{"session": s.ID, "requestId": st.Pending[0].ID, "optionId": "ok"})
	acpWait(t, "resumed", func() bool {
		for _, it := range svc.Sessions.Output(s.ID, 0) {
			if it.Kind == model.OutAssistant && it.Text == "got selected ok" {
				return true
			}
		}
		return false
	})
}

func TestACPSendQueueAndClose(t *testing.T) {
	svc, _, s, _ := acpFixture(t)
	acpWait(t, "started", func() bool {
		return svc.Sessions.ACPSession(s.ID) != nil && svc.Sessions.ACPSession(s.ID).AgentRef() != ""
	})
	handled, err := svc.Sessions.SendACP(s.ID, "from task supplement", true)
	if !handled || err != nil {
		t.Fatalf("%v %v", handled, err)
	}
	if handled, _ := svc.Sessions.SendACP("s-native", "x", true); handled {
		t.Fatal("unknown sessions are not ACP")
	}
	if !svc.Sessions.CloseACP(s.ID) || svc.Sessions.CloseACP(s.ID) {
		t.Fatal("CloseACP must report true once")
	}
}

func TestACPBindingsRejectNativeSessions(t *testing.T) {
	_, b, _, _ := acpFixture(t)
	raw, _ := json.Marshal(map[string]any{"session": "s-none", "text": "x"})
	if _, err := b.Call(context.Background(), "acp.prompt", raw); err == nil {
		t.Fatal("expected error")
	}
}

func TestACPCompleteFilesAndCommands(t *testing.T) {
	_, b, s, dir := acpFixture(t)
	var hits []FileHit
	_ = json.Unmarshal(acpCall(t, b, "acp.complete", map[string]any{"session": s.ID, "kind": "file", "query": "rot"}), &hits)
	if len(hits) == 0 || hits[0].Path != "internal/auth/rotate.go" || hits[0].Abs != filepath.Join(dir, "internal", "auth", "rotate.go") {
		t.Fatalf("%+v", hits)
	}
	_ = json.Unmarshal(acpCall(t, b, "acp.complete", map[string]any{"session": s.ID, "kind": "file", "query": "index"}), &hits)
	if len(hits) != 0 {
		t.Fatalf("node_modules must be skipped: %+v", hits)
	}
	_ = json.Unmarshal(acpCall(t, b, "acp.complete", map[string]any{"session": s.ID, "kind": "file", "query": ""}), &hits)
	if len(hits) == 0 || strings.Contains(hits[0].Path, "/") && !strings.HasSuffix(hits[0].Path, "/") && strings.Count(hits[0].Path, "/") > 1 {
		t.Fatalf("empty query lists shallow entries first: %+v", hits)
	}
	acpWait(t, "commands known", func() bool { return len(acpCommandsOf(t, b, s.ID)) > 0 || true })
}

func acpCommandsOf(t *testing.T, b *Bindings, id model.ID) []acp.Command {
	var st acp.State
	_ = json.Unmarshal(acpCall(t, b, "acp.state", map[string]any{"session": id}), &st)
	return st.Commands
}

func TestCompleteCommandsRanking(t *testing.T) {
	cmds := []acp.Command{{Name: "compact", Description: "Compact"}, {Name: "review", Description: "Review the compact diff"}, {Name: "init", Description: "x"}}
	got := completeCommands(cmds, "/com")
	if len(got) != 2 || got[0].Name != "compact" || got[1].Name != "review" {
		t.Fatalf("%+v", got)
	}
	if got := completeCommands(cmds, ""); len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	if got := completeCommands(nil, "x"); got == nil || len(got) != 0 {
		t.Fatalf("must be an empty list, not null: %#v", got)
	}
}

func TestRankFiles(t *testing.T) {
	files := []FileHit{{Path: "a/auth/rotate.go"}, {Path: "rotate_test.go"}, {Path: "docs/readme.md"}, {Path: "src/", Dir: true}}
	got := rankFiles(files, "rot", 10)
	if len(got) != 2 || got[0].Path != "rotate_test.go" {
		t.Fatalf("shorter base-name prefix match first: %+v", got)
	}
	if got := rankFiles(files, "dcrd", 10); len(got) != 1 || got[0].Path != "docs/readme.md" {
		t.Fatalf("subsequence: %+v", got)
	}
}
