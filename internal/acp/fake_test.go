package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
)

// fakeAgent is a scripted ACP agent. Prompts are commands:
//
//	hello            two message chunks, end_turn
//	tool <path>      tool_call, fs read/write, terminal, diff update, end_turn
//	perm             tool_call + request_permission; reports the outcome as text
//	block            streams a chunk, then waits for cancel or release()
//	crash            exits the process with code 3 (subprocess mode only)
//	usage            usage_update
type fakeAgent struct {
	conn *Conn
	proc bool // running as a subprocess (TestMain)

	mu       sync.Mutex
	initReq  json.RawMessage
	newReq   json.RawMessage
	prompts  []json.RawMessage
	outcome  string
	readErr  string
	cancels  int
	cancelCh chan struct{}
	relCh    chan struct{}
}

func newFakeAgent() *fakeAgent {
	return &fakeAgent{cancelCh: make(chan struct{}, 8), relCh: make(chan struct{}, 8)}
}

func (a *fakeAgent) release() { a.relCh <- struct{}{} }

func (a *fakeAgent) serve(r io.Reader, w io.Writer) {
	a.conn = NewConn(r, w, a, nil)
	_ = a.conn.Serve()
}

func (a *fakeAgent) update(sid string, u map[string]any) {
	_ = a.conn.Notify(MSessionUpdate, map[string]any{"sessionId": sid, "update": u})
}

func (a *fakeAgent) HandleNotification(method string, params json.RawMessage) {
	if method == MSessionCancel {
		a.mu.Lock()
		a.cancels++
		a.mu.Unlock()
		a.cancelCh <- struct{}{}
	}
}

func (a *fakeAgent) HandleRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case MInitialize:
		a.mu.Lock()
		a.initReq = params
		a.mu.Unlock()
		return map[string]any{
			"protocolVersion": 1,
			"agentCapabilities": map[string]any{
				"loadSession": true, "promptCapabilities": map[string]any{"image": true},
				"sessionCapabilities": map[string]any{"additionalDirectories": map[string]any{}},
			},
			"agentInfo": map[string]any{"name": "fake", "title": "Fake Agent", "version": "1"},
		}, nil
	case MSessionNew:
		a.mu.Lock()
		a.newReq = params
		a.mu.Unlock()
		return map[string]any{
			"sessionId": "sess-1",
			"modes": map[string]any{"currentModeId": "default", "availableModes": []map[string]any{
				{"id": "default", "name": "Default"}, {"id": "plan", "name": "Plan"}}},
			"configOptions": []map[string]any{{
				"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "m1",
				"options": []map[string]any{{"value": "m1", "name": "Model 1"}, {"value": "m2", "name": "Model 2"}},
			}},
		}, nil
	case MSessionLoad:
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(params, &p)
		a.update(p.SessionID, map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]any{"type": "text", "text": "old question"}})
		a.update(p.SessionID, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "old answer"}})
		return map[string]any{}, nil
	case MSessionSetConfig:
		var p struct {
			ConfigID string `json:"configId"`
			Value    string `json:"value"`
		}
		_ = json.Unmarshal(params, &p)
		return map[string]any{"configOptions": []map[string]any{{
			"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": p.Value,
			"options": []map[string]any{{"value": "m1", "name": "Model 1"}, {"value": "m2", "name": "Model 2"}},
		}}}, nil
	case MSessionSetMode:
		return map[string]any{}, nil
	case MSessionPrompt:
		return a.prompt(ctx, params)
	}
	return nil, &RPCError{Code: CodeMethodNotFound, Message: method}
}

func (a *fakeAgent) text(sid, s string) {
	a.update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": s}})
}

func (a *fakeAgent) prompt(ctx context.Context, params json.RawMessage) (any, error) {
	var p PromptRequest
	_ = json.Unmarshal(params, &p)
	a.mu.Lock()
	a.prompts = append(a.prompts, params)
	a.mu.Unlock()
	sid := p.SessionID
	text := ""
	for _, b := range p.Prompt {
		if b.Type == "text" {
			text += b.Text
		}
	}
	cmd, arg, _ := strings.Cut(text, " ")
	end := map[string]any{"stopReason": StopEndTurn}
	switch cmd {
	case "hello":
		a.update(sid, map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []map[string]any{
			{"name": "compact", "description": "Compact the context"},
			{"name": "review", "description": "Review changes", "input": map[string]any{"hint": "what to review"}}}})
		a.text(sid, "Hel")
		a.text(sid, "lo")
	case "usage":
		a.update(sid, map[string]any{"sessionUpdate": "usage_update", "used": 1200, "size": 200000, "cost": map[string]any{"amount": 0.02, "currency": "USD"}})
	case "tool":
		path := arg
		a.update(sid, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "tc1", "title": "Edit a.txt", "kind": "edit", "status": "pending",
			"locations": []map[string]any{{"path": path}}})
		var rd map[string]string
		if err := a.conn.Call(ctx, MFSRead, map[string]any{"sessionId": sid, "path": path}, &rd); err != nil {
			return nil, err
		}
		if err := a.conn.Call(ctx, MFSWrite, map[string]any{"sessionId": sid, "path": path, "content": strings.ToUpper(rd["content"])}, nil); err != nil {
			return nil, err
		}
		if err := a.conn.Call(ctx, MFSRead, map[string]any{"sessionId": sid, "path": outsidePath()}, &rd); err != nil {
			a.mu.Lock()
			a.readErr = err.Error()
			a.mu.Unlock()
		}
		var term map[string]string
		if err := a.conn.Call(ctx, MTermCreate, map[string]any{"sessionId": sid, "command": os.Args[0], "args": []string{"-test.run=^$"}, "env": []map[string]string{{"name": "CCE_FAKE_ECHO", "value": "1"}}}, &term); err != nil {
			return nil, err
		}
		a.update(sid, map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "tc1", "status": "in_progress",
			"content": []map[string]any{{"type": "terminal", "terminalId": term["terminalId"]}}})
		var ex struct {
			ExitCode *int `json:"exitCode"`
		}
		ref := map[string]string{"sessionId": sid, "terminalId": term["terminalId"]}
		if err := a.conn.Call(ctx, MTermWait, ref, &ex); err != nil {
			return nil, err
		}
		var out TerminalOutputResponse
		if err := a.conn.Call(ctx, MTermOutput, ref, &out); err != nil {
			return nil, err
		}
		_ = a.conn.Call(ctx, MTermRelease, ref, nil)
		a.update(sid, map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "tc1", "status": "completed",
			"content": []map[string]any{{"type": "diff", "path": path, "oldText": rd["content"], "newText": strings.ToUpper(rd["content"])}}})
		a.text(sid, fmt.Sprintf("exit=%d out=%s", *ex.ExitCode, strings.TrimSpace(out.Output)))
	case "perm":
		a.update(sid, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "tc2", "title": "rm -rf build", "kind": "execute", "status": "pending"})
		var resp RequestPermissionResponse
		err := a.conn.Call(ctx, MRequestPermission, map[string]any{"sessionId": sid,
			"toolCall": map[string]any{"toolCallId": "tc2", "title": "rm -rf build", "kind": "execute"},
			"options": []map[string]any{
				{"optionId": "allow", "name": "Allow once", "kind": "allow_once"},
				{"optionId": "always", "name": "Always allow", "kind": "allow_always"},
				{"optionId": "reject", "name": "Reject", "kind": "reject_once"}}}, &resp)
		if err != nil {
			return nil, err
		}
		o := resp.Outcome.Outcome + ":" + resp.Outcome.OptionID
		a.mu.Lock()
		a.outcome = o
		a.mu.Unlock()
		a.text(sid, "outcome="+o)
	case "block":
		a.text(sid, "working")
		select {
		case <-a.cancelCh:
			return map[string]any{"stopReason": StopCancelled}, nil
		case <-a.relCh:
			a.text(sid, " finished")
		}
	case "crash":
		fmt.Fprintln(os.Stderr, "fatal: boom")
		os.Exit(3)
	}
	return end, nil
}

func outsidePath() string {
	if v := os.Getenv("CCE_OUTSIDE"); v != "" {
		return v
	}
	d, _ := os.UserHomeDir()
	return d + string(os.PathSeparator) + "outside-secret.txt"
}

func runFakeAgent(r io.Reader, w io.Writer) {
	a := newFakeAgent()
	a.proc = true
	fmt.Fprintln(os.Stderr, "fake agent booted")
	a.serve(r, w)
}

func TestMain(m *testing.M) {
	if os.Getenv("CCE_FAKE_ACP") == "1" {
		runFakeAgent(os.Stdin, os.Stdout)
		return
	}
	if os.Getenv("CCE_FAKE_ECHO") == "1" { // terminal child of the fake agent
		fmt.Println("hi from terminal")
		return
	}
	os.Exit(m.Run())
}

var _ = testing.Short
