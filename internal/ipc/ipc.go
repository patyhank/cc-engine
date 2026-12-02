// Package ipc is the local transport between the relay processes and the
// GUI: a Windows named pipe (unix socket elsewhere), JSON-RPC 2.0 with
// newline-delimited messages, one connection per relay process, authenticated
// by a per-user token file (paths.Home()/ipc.token).
//
// The GUI calls Serve with a Handler; relays call Dial and then
// Client.Call. The first message on every connection must be
// {"method":"auth","params":{"token":...}}.
//
// OWNER: agent "bridge".
package ipc

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/paths"
)

// Method names served by the GUI.
const (
	MethodAuth     = "auth"
	MethodHook     = "hook"
	MethodMCPTools = "mcp.tools"
	MethodMCPCall  = "mcp.call"
	MethodPing     = "ping"
	MethodUsage    = "usage" // statusline relay -> GUI (optional UsageHandler)
)

// UsageRequest is the params of the "usage" method: one statusline report.
type UsageRequest struct {
	Agent   string          `json:"agent"`
	Session string          `json:"session,omitempty"`
	Time    time.Time       `json:"time"`
	Payload json.RawMessage `json:"payload"` // the agent's raw statusline JSON
}

// UsageHandler is an optional interface of the Handler: when implemented it
// receives "usage" reports; otherwise the method is accepted and dropped.
type UsageHandler interface {
	Usage(ctx context.Context, req UsageRequest) error
}

// maxLine bounds one JSON-RPC message (artifacts can be large).
const maxLine = 64 << 20

// ErrAlreadyRunning is returned by Serve when another GUI owns the endpoint.
var ErrAlreadyRunning = errors.New("ipc: another cc-engine instance is already running")

// HookRequest is the params of the "hook" method.
type HookRequest struct {
	Agent   string          `json:"agent"`
	Event   string          `json:"event"`
	Session string          `json:"session"`
	Payload json.RawMessage `json:"payload"` // the agent's raw hook JSON
}

// Tool describes one MCP tool (result item of "mcp.tools").
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// Content is one MCP content block.
type Content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// CallResult is the result of "mcp.call".
type CallResult struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// CallRequest is the params of "mcp.call".
type CallRequest struct {
	Session   string          `json:"session"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// Handler is implemented by the GUI (app) and served over IPC.
type Handler interface {
	// Hook handles one hook event. A non-empty result is printed on the
	// relay's stdout (e.g. a block decision).
	Hook(ctx context.Context, req HookRequest) (json.RawMessage, error)
	// MCPTools lists the tools visible to a session.
	MCPTools(ctx context.Context, session string) ([]Tool, error)
	// MCPCall runs one tool for a session.
	MCPCall(ctx context.Context, req CallRequest) (CallResult, error)
}

// TokenPath is where the GUI stores the shared secret.
func TokenPath() string { return filepath.Join(paths.Home(), "ipc.token") }

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func newToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func readToken() (string, error) {
	b, err := os.ReadFile(TokenPath())
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// IsRunning reports whether a GUI is accepting connections.
func IsRunning() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	c, err := dialRaw(ctx)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// ------------------------------------------------------------------ server

// Serve listens on the IPC endpoint and serves h until ctx is cancelled. It
// (re)creates the token file. It returns ErrAlreadyRunning if another GUI is
// already listening.
func Serve(ctx context.Context, h Handler) error {
	if IsRunning() {
		return ErrAlreadyRunning
	}
	ln, err := listen()
	if err != nil {
		return fmt.Errorf("ipc: listen: %w", err)
	}
	tok, err := newToken()
	if err != nil {
		_ = ln.Close()
		return err
	}
	if err := os.MkdirAll(paths.Home(), 0o755); err != nil {
		_ = ln.Close()
		return err
	}
	if err := os.WriteFile(TokenPath(), []byte(tok), 0o600); err != nil {
		_ = ln.Close()
		return err
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			serveConn(ctx, conn, h, tok)
		}()
	}
}

type connWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (c *connWriter) send(m rpcMsg) {
	m.JSONRPC = "2.0"
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, _ = c.w.Write(append(b, '\n'))
}

func serveConn(ctx context.Context, conn net.Conn, h Handler, token string) {
	defer conn.Close()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { <-cctx.Done(); _ = conn.Close() }()

	w := &connWriter{w: conn}
	r := bufio.NewReaderSize(conn, 64<<10)
	authed := false
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		line, err := readLine(r)
		if err != nil {
			return
		}
		var m rpcMsg
		if json.Unmarshal(line, &m) != nil || m.Method == "" {
			continue
		}
		if !authed {
			var p struct {
				Token string `json:"token"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if m.Method != MethodAuth || subtle.ConstantTimeCompare([]byte(p.Token), []byte(token)) != 1 {
				w.send(rpcMsg{ID: m.ID, Error: &rpcError{Code: -32001, Message: "unauthorized"}})
				return
			}
			authed = true
			w.send(rpcMsg{ID: m.ID, Result: json.RawMessage("true")})
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := dispatch(cctx, h, m)
			if len(m.ID) == 0 {
				return // notification
			}
			if err != nil {
				w.send(rpcMsg{ID: m.ID, Error: &rpcError{Code: -32000, Message: err.Error()}})
				return
			}
			if res == nil {
				res = json.RawMessage("null")
			}
			w.send(rpcMsg{ID: m.ID, Result: res})
		}()
	}
}

func dispatch(ctx context.Context, h Handler, m rpcMsg) (json.RawMessage, error) {
	switch m.Method {
	case MethodPing:
		return json.RawMessage("true"), nil
	case MethodUsage:
		var req UsageRequest
		if err := json.Unmarshal(m.Params, &req); err != nil {
			return nil, err
		}
		if uh, ok := h.(UsageHandler); ok {
			if err := uh.Usage(ctx, req); err != nil {
				return nil, err
			}
		}
		return json.RawMessage("true"), nil
	case MethodHook:
		var req HookRequest
		if err := json.Unmarshal(m.Params, &req); err != nil {
			return nil, err
		}
		res, err := h.Hook(ctx, req)
		if err != nil {
			return nil, err
		}
		if len(res) == 0 {
			return json.RawMessage("null"), nil
		}
		return res, nil
	case MethodMCPTools:
		var p struct {
			Session string `json:"session"`
		}
		_ = json.Unmarshal(m.Params, &p)
		tools, err := h.MCPTools(ctx, p.Session)
		if err != nil {
			return nil, err
		}
		if tools == nil {
			tools = []Tool{}
		}
		return json.Marshal(tools)
	case MethodMCPCall:
		var req CallRequest
		if err := json.Unmarshal(m.Params, &req); err != nil {
			return nil, err
		}
		res, err := h.MCPCall(ctx, req)
		if err != nil {
			return nil, err
		}
		return json.Marshal(res)
	}
	return nil, fmt.Errorf("unknown method %q", m.Method)
}

func readLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > maxLine {
			return nil, errors.New("ipc: message too large")
		}
		if err == nil {
			return buf, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return nil, err
	}
}

// ------------------------------------------------------------------ client

// Client is one authenticated connection to the GUI. It is safe for
// concurrent use.
type Client struct {
	conn    net.Conn
	w       connWriter
	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan rpcMsg
	closed  chan struct{}
	err     error
}

// Dial connects to the running GUI and authenticates.
func Dial(ctx context.Context) (*Client, error) {
	tok, err := readToken()
	if err != nil {
		return nil, fmt.Errorf("ipc: no token (GUI not started?): %w", err)
	}
	conn, err := dialRaw(ctx)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn, w: connWriter{w: conn}, pending: map[int64]chan rpcMsg{}, closed: make(chan struct{})}
	go c.readLoop()
	if err := c.Call(ctx, MethodAuth, map[string]string{"token": tok}, nil); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) readLoop() {
	r := bufio.NewReaderSize(c.conn, 64<<10)
	var rerr error
	for {
		line, err := readLine(r)
		if err != nil {
			rerr = err
			break
		}
		var m rpcMsg
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		var id int64
		if json.Unmarshal(m.ID, &id) != nil {
			continue
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
	c.mu.Lock()
	if c.err == nil {
		c.err = rerr
	}
	c.mu.Unlock()
	close(c.closed)
}

// ErrClosed is returned by Call after the connection dropped.
var ErrClosed = errors.New("ipc: connection closed")

// Call invokes method with params (any JSON-marshalable value or nil) and
// decodes the result into out (may be nil).
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	ch := make(chan rpcMsg, 1)
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.pending[id] = ch
	c.mu.Unlock()
	idRaw, _ := json.Marshal(id)
	c.w.send(rpcMsg{ID: idRaw, Method: method, Params: raw})
	select {
	case m := <-ch:
		if m.Error != nil {
			return m.Error
		}
		if out != nil && len(m.Result) > 0 {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	case <-c.closed:
		return ErrClosed
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return ctx.Err()
	}
}

// Close drops the connection.
func (c *Client) Close() error { return c.conn.Close() }

// IsRPCError reports whether err is an error returned by the GUI (as opposed
// to a transport failure).
func IsRPCError(err error) bool {
	var e *rpcError
	return errors.As(err, &e)
}
