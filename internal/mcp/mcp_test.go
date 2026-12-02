package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

type client struct {
	t  *testing.T
	in io.WriteCloser
	br *bufio.Reader
}

func newClient(t *testing.T, s *Server) *client {
	pr, pw := io.Pipe()
	rr, rw := io.Pipe()
	go func() { _ = s.Serve(context.Background(), pr, rw); rw.Close() }()
	return &client{t: t, in: pw, br: bufio.NewReader(rr)}
}

func (c *client) send(s string) { _, _ = io.WriteString(c.in, s+"\n") }

func (c *client) recv() map[string]any {
	c.t.Helper()
	ch := make(chan string, 1)
	go func() { l, _ := c.br.ReadString('\n'); ch <- l }()
	select {
	case l := <-ch:
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			c.t.Fatalf("bad json %q: %v", l, err)
		}
		return m
	case <-time.After(3 * time.Second):
		c.t.Fatal("timeout waiting for response")
	}
	return nil
}

func TestProtocol(t *testing.T) {
	s := &Server{Call: func(ctx context.Context, name string, args json.RawMessage) (Result, error) {
		if name == "fail" {
			return ErrorResult("nope"), nil
		}
		return TextResult(name + ":" + string(args)), nil
	}}
	c := newClient(t, s)

	c.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	r := c.recv()
	res := r["result"].(map[string]any)
	if res["protocolVersion"] != "2025-06-18" || res["serverInfo"].(map[string]any)["name"] != "cc-engine" {
		t.Fatalf("init: %v", r)
	}
	// notification: no response; the next response must belong to id 2.
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	c.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if r := c.recv(); r["id"].(float64) != 2 {
		t.Fatalf("ping: %v", r)
	}

	c.send(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	r = c.recv()
	tools := r["result"].(map[string]any)["tools"].([]any)
	if len(tools) != len(CoreTools()) {
		t.Fatalf("tools: %d", len(tools))
	}

	c.send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"delegate","arguments":{"a":1}}}`)
	r = c.recv()
	txt := r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if txt != `delegate:{"a":1}` {
		t.Fatalf("call: %v", r)
	}
	c.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fail"}}`)
	r = c.recv()
	if r["result"].(map[string]any)["isError"] != true {
		t.Fatalf("isError: %v", r)
	}
	c.send(`{"jsonrpc":"2.0","id":6,"method":"nope"}`)
	r = c.recv()
	if r["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("unknown: %v", r)
	}
	c.send("not json")
	if r = c.recv(); r["error"].(map[string]any)["code"].(float64) != -32700 {
		t.Fatalf("parse: %v", r)
	}
}

func TestCancel(t *testing.T) {
	started := make(chan struct{})
	s := &Server{Call: func(ctx context.Context, name string, args json.RawMessage) (Result, error) {
		close(started)
		<-ctx.Done()
		return Result{}, ctx.Err()
	}}
	c := newClient(t, s)
	c.send(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"slow"}}`)
	<-started
	c.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`)
	c.send(`{"jsonrpc":"2.0","id":8,"method":"ping"}`)
	// The cancelled call may answer with an error; ping must still answer.
	for i := 0; i < 2; i++ {
		if r := c.recv(); r["id"].(float64) == 8 {
			return
		}
	}
	t.Fatal("ping never answered")
}

func TestCoreTools(t *testing.T) {
	want := []string{"delegate", "task_report", "task_wait", "task_get", "task_supplement", "artifact_create", "artifact_update", "artifact_get", "sessions_list", "projects_list"}
	got := CoreTools()
	if len(got) != len(want) {
		t.Fatalf("got %d tools", len(got))
	}
	for i, tl := range got {
		if tl.Name != want[i] {
			t.Errorf("tool %d = %s", i, tl.Name)
		}
		var sc map[string]any
		if err := json.Unmarshal(tl.InputSchema, &sc); err != nil || sc["type"] != "object" {
			t.Errorf("%s: bad schema", tl.Name)
		}
		if len(tl.Description) < 40 {
			t.Errorf("%s: description too short", tl.Name)
		}
	}
	d := got[0]
	if !strings.Contains(d.Description, "DELEGATE WHEN") {
		t.Error("delegate description must teach when to delegate")
	}
	var sc struct {
		Required   []string       `json:"required"`
		Properties map[string]any `json:"properties"`
	}
	_ = json.Unmarshal(d.InputSchema, &sc)
	for _, p := range []string{"title", "goal", "doneWhen", "agent", "model", "mode", "isolate", "branchHint", "handoff", "autoSendSeconds", "folder"} {
		if _, ok := sc.Properties[p]; !ok {
			t.Errorf("delegate missing %s", p)
		}
	}
}
