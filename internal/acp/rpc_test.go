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
	"testing"
	"time"
)

type echoHandler struct {
	mu    sync.Mutex
	notes []string
}

func (h *echoHandler) HandleRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "echo":
		return json.RawMessage(params), nil
	case "slow":
		time.Sleep(100 * time.Millisecond)
		return "slow", nil
	case "fail":
		return nil, &RPCError{Code: -32001, Message: "nope"}
	case "panic":
		panic("boom")
	}
	return nil, &RPCError{Code: CodeMethodNotFound, Message: method}
}

func (h *echoHandler) HandleNotification(method string, params json.RawMessage) {
	h.mu.Lock()
	h.notes = append(h.notes, method)
	h.mu.Unlock()
}

func pair(t *testing.T, ha, hb Handler) (*Conn, *Conn) {
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	a := NewConn(ar, aw, ha, nil)
	b := NewConn(br, bw, hb, nil)
	go func() { _ = a.Serve() }()
	go func() { _ = b.Serve() }()
	t.Cleanup(func() { _ = aw.Close(); _ = bw.Close(); a.Close(); b.Close() })
	return a, b
}

func TestConnCallAndErrors(t *testing.T) {
	a, _ := pair(t, nil, &echoHandler{})
	var out map[string]int
	if err := a.Call(context.Background(), "echo", map[string]int{"x": 7}, &out); err != nil || out["x"] != 7 {
		t.Fatalf("%v %v", err, out)
	}
	err := a.Call(context.Background(), "fail", nil, nil)
	if re, ok := err.(*RPCError); !ok || re.Code != -32001 {
		t.Fatalf("%v", err)
	}
	err = a.Call(context.Background(), "unknown", nil, nil)
	if re, ok := err.(*RPCError); !ok || re.Code != CodeMethodNotFound {
		t.Fatalf("%v", err)
	}
	err = a.Call(context.Background(), "panic", nil, nil)
	if re, ok := err.(*RPCError); !ok || re.Code != CodeInternal {
		t.Fatalf("handler panics must become internal errors: %v", err)
	}
}

func TestConnConcurrentRequestsAndNotifications(t *testing.T) {
	h := &echoHandler{}
	a, _ := pair(t, nil, h)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var s string
			if err := a.Call(context.Background(), "slow", nil, &s); err != nil || s != "slow" {
				t.Errorf("%v %q", err, s)
			}
		}()
	}
	for i := 0; i < 5; i++ {
		_ = a.Notify("note", nil)
	}
	wg.Wait()
	time.Sleep(20 * time.Millisecond)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.notes) != 5 {
		t.Fatalf("notes %v", h.notes)
	}
}

func TestConnToleratesJunkAndStringIDs(t *testing.T) {
	cr, cw := io.Pipe() // test writes to the conn through cw, reads replies from ar
	ar, aw := io.Pipe()
	c := NewConn(cr, aw, &echoHandler{}, nil)
	go func() { _ = c.Serve() }()
	defer c.Close()
	go func() {
		_, _ = io.WriteString(cw, "starting up...\n\n{not json}\n")
		_, _ = io.WriteString(cw, `{"jsonrpc":"2.0","id":"abc-1","method":"echo","params":{"k":1}}`+"\n")
	}()
	buf := make([]byte, 4096)
	n, _ := ar.Read(buf)
	line := strings.TrimSpace(string(buf[:n]))
	var m message
	if err := json.Unmarshal([]byte(line), &m); err != nil || string(m.ID) != `"abc-1"` || !strings.Contains(string(m.Result), `"k":1`) {
		t.Fatalf("reply %q", line)
	}
}

func TestConnClosedFailsPending(t *testing.T) {
	ar, bw := io.Pipe()
	sink, aw := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, sink) }()
	a := NewConn(ar, aw, nil, nil)
	go func() { _ = a.Serve() }()
	errc := make(chan error, 1)
	go func() { errc <- a.Call(context.Background(), "x", nil, nil) }()
	time.Sleep(30 * time.Millisecond)
	_ = bw.Close() // EOF on the reader
	select {
	case err := <-errc:
		if err != ErrClosed {
			t.Fatalf("%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending call must fail on EOF")
	}
	if err := a.Call(context.Background(), "y", nil, nil); err != ErrClosed {
		t.Fatalf("%v", err)
	}
}

func TestConnCallContext(t *testing.T) {
	a, b := pair(t, nil, &echoHandler{})
	_ = b
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	// "slow" takes 100ms; the caller gives up earlier
	if err := a.Call(ctx, "slow", nil, nil); err != context.DeadlineExceeded {
		t.Fatalf("%v", err)
	}
}

func TestFSRestrictsToRoots(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	extra := t.TempDir()
	fs := NewFS([]string{root}, extra)
	in := filepath.Join(root, "sub", "a.txt")
	if err := fs.Write(WriteTextFileRequest{Path: in, Content: "l1\nl2\nl3\n"}); err != nil {
		t.Fatal(err)
	}
	if s, err := fs.Read(ReadTextFileRequest{Path: in}); err != nil || s != "l1\nl2\nl3\n" {
		t.Fatalf("%q %v", s, err)
	}
	if s, _ := fs.Read(ReadTextFileRequest{Path: in, Line: 2, Limit: 1}); s != "l2\n" {
		t.Fatalf("window %q", s)
	}
	if s, _ := fs.Read(ReadTextFileRequest{Path: in, Line: 3}); s != "l3\n" {
		t.Fatalf("from line %q", s)
	}
	if err := fs.Write(WriteTextFileRequest{Path: filepath.Join(other, "x"), Content: "no"}); err == nil {
		t.Fatal("write outside roots must fail")
	}
	if _, err := fs.Read(ReadTextFileRequest{Path: filepath.Join(other, "x")}); err == nil {
		t.Fatal("read outside roots must fail")
	}
	if err := fs.Write(WriteTextFileRequest{Path: filepath.Join(root, "..", filepath.Base(other), "x"), Content: "no"}); err == nil {
		t.Fatal("dot-dot escape must fail")
	}
	ex := filepath.Join(extra, "att.png")
	_ = os.WriteFile(ex, []byte("img"), 0o600)
	if _, err := fs.Read(ReadTextFileRequest{Path: ex}); err != nil {
		t.Fatalf("read-only root must be readable: %v", err)
	}
	if err := fs.Write(WriteTextFileRequest{Path: ex, Content: "x"}); err == nil {
		t.Fatal("read-only root must not be writable")
	}
	if _, err := fs.Read(ReadTextFileRequest{Path: "relative.txt"}); err == nil {
		t.Fatal("relative paths must be refused")
	}
}

func TestFSSymlinkEscape(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	if err := os.Symlink(other, filepath.Join(root, "link")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	fs := NewFS([]string{root})
	if err := fs.Write(WriteTextFileRequest{Path: filepath.Join(root, "link", "x.txt"), Content: "no"}); err == nil {
		t.Fatal("a symlink out of the project must not be followed")
	}
}

func TestTerminals(t *testing.T) {
	dir := t.TempDir()
	ts := NewTerminals(NewFS([]string{dir}), dir)
	defer ts.Close()
	name, args := "echo", []string{"hello"}
	if runtime.GOOS == "windows" {
		name, args = "cmd", []string{"/C", "echo hello"}
	}
	id, err := ts.Create(CreateTerminalRequest{Command: name, Args: args})
	if err != nil {
		t.Fatal(err)
	}
	st, err := ts.Wait(id, nil)
	if err != nil || st.ExitCode == nil || *st.ExitCode != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	out, _ := ts.Output(id)
	if !strings.Contains(out.Output, "hello") || out.ExitStatus == nil {
		t.Fatalf("%+v", out)
	}
	// whole command line in "command", no args: goes through the shell
	id2, err := ts.Create(CreateTerminalRequest{Command: "echo shell-line"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ts.Wait(id2, nil)
	if !strings.Contains(ts.Text(id2), "shell-line") {
		t.Fatalf("shell fallback: %q", ts.Text(id2))
	}
	if _, err := ts.Create(CreateTerminalRequest{Command: "echo", Cwd: t.TempDir()}); err == nil {
		t.Fatal("cwd outside the project must be refused")
	}
	if err := ts.Release(id); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Output(id); err == nil {
		t.Fatal("released terminal must be gone")
	}
}

func TestTerminalKillAndLimit(t *testing.T) {
	dir := t.TempDir()
	ts := NewTerminals(nil, dir)
	defer ts.Close()
	sleep := []string{"sleep", "30"}
	if runtime.GOOS == "windows" {
		sleep = []string{"ping", "-n", "30", "127.0.0.1"}
	}
	id, err := ts.Create(CreateTerminalRequest{Command: sleep[0], Args: sleep[1:], OutputByteLimit: 16})
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := ts.Output(id); out.ExitStatus != nil {
		t.Fatal("still running")
	}
	_ = ts.Kill(id)
	done := make(chan struct{})
	go func() { _, _ = ts.Wait(id, nil); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("kill did not end the process")
	}
	out, _ := ts.Output(id)
	if out.ExitStatus == nil || out.ExitStatus.Signal == nil || len(out.Output) > 16 {
		t.Fatalf("%+v", out)
	}
}
