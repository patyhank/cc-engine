// Package acp is a client for the Agent Client Protocol
// (https://agentclientprotocol.com): JSON-RPC 2.0 over stdio, one JSON object
// per line. cc-engine runs agy, opencode and grok entirely over it: the
// conversation is rendered by cc-engine and the input box is its own.
//
// Layers: rpc.go (framing and correlation), types.go (wire types), client.go
// (typed agent methods), fs.go / term.go (agent-to-client services), mapper.go
// (session/update to model.OutputItem), session.go (the host the app drives),
// runner.go (headless tasks over ACP).
package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"
)

// JSON-RPC error codes used by ACP.
const (
	CodeParse          = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternal       = -32603
	CodeAuthRequired   = -32000
)

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return "acp: " + e.Message + " (" + strconv.Itoa(e.Code) + ")" }

// ErrClosed is returned by calls on a closed connection.
var ErrClosed = errors.New("acp: connection closed")

// Handler serves the agent-to-client direction.
type Handler interface {
	// HandleRequest runs one request; the result is marshalled as the
	// response. Return an *RPCError to control the error code. It runs in its
	// own goroutine and may block (permission prompts).
	HandleRequest(ctx context.Context, method string, params json.RawMessage) (any, error)
	// HandleNotification is called in arrival order from the read loop and
	// must return quickly.
	HandleNotification(method string, params json.RawMessage)
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// Conn is a bidirectional JSON-RPC connection.
type Conn struct {
	r   *bufio.Reader
	w   io.Writer
	wmu sync.Mutex
	h   Handler
	log *slog.Logger

	mu      sync.Mutex
	next    int64
	pending map[string]chan *message
	closed  bool
	err     error
	done    chan struct{}

	ctx    context.Context
	cancel context.CancelFunc
}

// NewConn wraps r (agent stdout) and w (agent stdin). Call Serve to start
// reading. h may be nil (every incoming request is answered "method not found").
func NewConn(r io.Reader, w io.Writer, h Handler, log *slog.Logger) *Conn {
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Conn{
		r: bufio.NewReaderSize(r, 64<<10), w: w, h: h, log: log,
		pending: map[string]chan *message{}, done: make(chan struct{}),
		ctx: ctx, cancel: cancel,
	}
}

// Serve reads messages until EOF or Close and returns the terminal error
// (nil on a clean EOF). Run it in a goroutine.
func (c *Conn) Serve() error {
	var err error
	for {
		line, rerr := c.r.ReadBytes('\n')
		if t := bytes.TrimSpace(line); len(t) > 0 {
			c.dispatch(t)
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				err = rerr
			}
			break
		}
	}
	c.shutdown(err)
	return err
}

// Done is closed when the read loop ended.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err is the reason the connection ended (nil while open or after clean EOF).
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Conn) shutdown(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed, c.err = true, err
	pend := c.pending
	c.pending = map[string]chan *message{}
	c.mu.Unlock()
	c.cancel()
	for _, ch := range pend {
		close(ch) // waiters see a nil message and report ErrClosed
	}
	close(c.done)
}

// Close fails every pending call and cancels running handlers. It does not
// close the underlying streams.
func (c *Conn) Close() { c.shutdown(nil) }

func (c *Conn) dispatch(line []byte) {
	if line[0] != '{' {
		c.log.Debug("acp: non-JSON line on stdout", "line", trunc(string(line), 200))
		return
	}
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		c.log.Debug("acp: bad JSON", "err", err, "line", trunc(string(line), 200))
		return
	}
	switch {
	case m.Method != "" && len(m.ID) > 0 && string(m.ID) != "null":
		go c.serveRequest(m)
	case m.Method != "":
		if c.h != nil {
			c.h.HandleNotification(m.Method, m.Params)
		}
	case len(m.ID) > 0:
		c.mu.Lock()
		ch := c.pending[string(m.ID)]
		delete(c.pending, string(m.ID))
		c.mu.Unlock()
		if ch != nil {
			ch <- &m
		}
	}
}

func (c *Conn) serveRequest(m message) {
	resp := message{JSONRPC: "2.0", ID: m.ID}
	var res any
	var err error
	if c.h == nil {
		err = &RPCError{Code: CodeMethodNotFound, Message: "method not found: " + m.Method}
	} else {
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = &RPCError{Code: CodeInternal, Message: fmt.Sprint("panic: ", r)}
				}
			}()
			res, err = c.h.HandleRequest(c.ctx, m.Method, m.Params)
		}()
	}
	if err != nil {
		var re *RPCError
		if !errors.As(err, &re) {
			re = &RPCError{Code: CodeInternal, Message: err.Error()}
		}
		resp.Error = re
	} else {
		b, merr := json.Marshal(res)
		if merr != nil {
			resp.Error = &RPCError{Code: CodeInternal, Message: merr.Error()}
		} else {
			if res == nil {
				b = []byte("null")
			}
			resp.Result = b
		}
	}
	if werr := c.write(&resp); werr != nil {
		c.log.Debug("acp: write response failed", "err", werr)
	}
}

func (c *Conn) write(m *message) error {
	m.JSONRPC = "2.0"
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(b)
	return err
}

// Call sends a request and waits for its response, decoding the result into
// out (may be nil). Cancelling ctx abandons the wait; the agent is not told
// (use the protocol's own cancel notification for that).
func (c *Conn) Call(ctx context.Context, method string, params, out any) error {
	pb, err := json.Marshal(params)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	c.next++
	id := strconv.FormatInt(c.next, 10)
	ch := make(chan *message, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.write(&message{ID: json.RawMessage(id), Method: method, Params: pb}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return err
	}
	select {
	case m := <-ch:
		if m == nil {
			return ErrClosed
		}
		if m.Error != nil {
			return m.Error
		}
		if out != nil && len(m.Result) > 0 && string(m.Result) != "null" {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return ctx.Err()
	}
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	pb, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.write(&message{Method: method, Params: pb})
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
