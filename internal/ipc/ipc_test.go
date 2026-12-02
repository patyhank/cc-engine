package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

type fake struct{}

func (fake) Hook(ctx context.Context, r HookRequest) (json.RawMessage, error) {
	if r.Event == "boom" {
		return nil, errors.New("boom")
	}
	if r.Event == "PreToolUse" {
		return json.RawMessage(`{"decision":"block"}`), nil
	}
	return nil, nil
}
func (fake) MCPTools(ctx context.Context, s string) ([]Tool, error) {
	return []Tool{{Name: "t-" + s, Description: "d", InputSchema: json.RawMessage(`{"type":"object"}`)}}, nil
}
func (fake) MCPCall(ctx context.Context, r CallRequest) (CallResult, error) {
	return CallResult{Content: []Content{{Type: "text", Text: r.Name + string(r.Arguments)}}}, nil
}

func start(t *testing.T) context.CancelFunc {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, fake{}) }()
	deadline := time.Now().Add(5 * time.Second)
	for !IsRunning() {
		if time.Now().After(deadline) {
			t.Fatal("server did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() { cancel(); <-done })
	return cancel
}

func TestRoundTrip(t *testing.T) {
	start(t)
	ctx := context.Background()
	c, err := Dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	var tools []Tool
	if err := c.Call(ctx, MethodMCPTools, map[string]string{"session": "s1"}, &tools); err != nil || len(tools) != 1 || tools[0].Name != "t-s1" {
		t.Fatalf("tools=%v err=%v", tools, err)
	}
	var res CallResult
	if err := c.Call(ctx, MethodMCPCall, CallRequest{Session: "s1", Name: "x", Arguments: json.RawMessage(`{"a":1}`)}, &res); err != nil || res.Content[0].Text != `x{"a":1}` {
		t.Fatalf("res=%v err=%v", res, err)
	}
	var hr json.RawMessage
	if err := c.Call(ctx, MethodHook, HookRequest{Agent: "claude", Event: "PreToolUse", Payload: json.RawMessage(`{}`)}, &hr); err != nil || string(hr) != `{"decision":"block"}` {
		t.Fatalf("hook=%s err=%v", hr, err)
	}
	err = c.Call(ctx, MethodHook, HookRequest{Event: "boom"}, nil)
	if err == nil || !IsRPCError(err) {
		t.Fatalf("want rpc error, got %v", err)
	}
	if err := c.Call(ctx, "nope", nil, nil); err == nil {
		t.Fatal("unknown method should fail")
	}
}

func TestBadToken(t *testing.T) {
	start(t)
	if err := os.WriteFile(TokenPath(), []byte("wrong"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Dial(context.Background()); err == nil {
		t.Fatal("dial with a wrong token must fail")
	}
}

func TestSecondServe(t *testing.T) {
	start(t)
	if err := Serve(context.Background(), fake{}); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("got %v", err)
	}
}

func TestNotRunning(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	if IsRunning() {
		t.Fatal("nothing should be running")
	}
	if _, err := Dial(context.Background()); err == nil {
		t.Fatal("dial should fail")
	}
}
