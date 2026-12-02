// Package mcp is a minimal MCP (JSON-RPC over stdio) server: initialize,
// notifications/initialized, tools/list, tools/call, ping. Messages are
// newline-delimited JSON. Core tools (delegate, task_wait, ...) are described
// by CoreTools; the GUI decides what each session actually sees.
//
// OWNER: agent "bridge".
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

// ProtocolVersion is the MCP revision this server speaks.
const ProtocolVersion = "2025-06-18"

// Tool is one MCP tool definition.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// Content is a content block of a tool result.
type Content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Result is a tool call result.
type Result struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// TextResult is a successful single-text result.
func TextResult(s string) Result { return Result{Content: []Content{{Type: "text", Text: s}}} }

// ErrorResult is a tool-level error the model can read and react to.
func ErrorResult(s string) Result {
	return Result{Content: []Content{{Type: "text", Text: s}}, IsError: true}
}

// Server serves MCP over a reader/writer pair.
type Server struct {
	Name         string
	Version      string
	Instructions string
	// Tools lists the tools. Nil means CoreTools().
	Tools func(ctx context.Context) ([]Tool, error)
	// Call runs one tool. A returned error becomes a JSON-RPC error; use
	// ErrorResult for failures the model should see.
	Call func(ctx context.Context, name string, args json.RawMessage) (Result, error)
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve reads requests from r until EOF or ctx is done. Requests run
// concurrently (tools/call may block for a long time); responses are
// serialized on w.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wmu sync.Mutex
	send := func(m message) {
		m.JSONRPC = "2.0"
		b, err := json.Marshal(m)
		if err != nil {
			return
		}
		wmu.Lock()
		defer wmu.Unlock()
		_, _ = w.Write(append(b, '\n'))
	}
	var wg sync.WaitGroup
	defer wg.Wait()

	var imu sync.Mutex
	inflight := map[string]context.CancelFunc{}

	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := readLine(br)
		if len(line) > 0 {
			var m message
			if json.Unmarshal(line, &m) != nil {
				send(message{ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error"}})
			} else if m.Method == "notifications/cancelled" {
				var p struct {
					RequestID json.RawMessage `json:"requestId"`
				}
				_ = json.Unmarshal(m.Params, &p)
				imu.Lock()
				if c := inflight[string(p.RequestID)]; c != nil {
					c()
				}
				imu.Unlock()
			} else if m.Method != "" {
				rctx, rcancel := context.WithCancel(ctx)
				key := string(m.ID)
				if len(m.ID) > 0 {
					imu.Lock()
					inflight[key] = rcancel
					imu.Unlock()
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer rcancel()
					defer func() {
						if len(m.ID) > 0 {
							imu.Lock()
							delete(inflight, key)
							imu.Unlock()
						}
					}()
					res, rerr := s.handle(rctx, m)
					if len(m.ID) == 0 {
						return // notification: never answer
					}
					if rctx.Err() != nil && rerr == nil && res == nil {
						return
					}
					if rerr != nil {
						send(message{ID: m.ID, Error: rerr})
						return
					}
					send(message{ID: m.ID, Result: res})
				}()
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func readLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		buf = append(buf, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, err
	}
}

func (s *Server) handle(ctx context.Context, m message) (any, *rpcError) {
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		ver := ProtocolVersion
		switch p.ProtocolVersion { // echo versions we are wire-compatible with
		case "2025-03-26", "2024-11-05", ProtocolVersion:
			ver = p.ProtocolVersion
		}
		name, v := s.Name, s.Version
		if name == "" {
			name = "cc-engine"
		}
		if v == "" {
			v = "0.1.0"
		}
		res := map[string]any{
			"protocolVersion": ver,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": name, "version": v},
		}
		if s.Instructions != "" {
			res["instructions"] = s.Instructions
		}
		return res, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		var tools []Tool
		var err error
		if s.Tools != nil {
			tools, err = s.Tools(ctx)
		} else {
			tools = CoreTools()
		}
		if err != nil {
			return nil, &rpcError{Code: -32603, Message: err.Error()}
		}
		if tools == nil {
			tools = []Tool{}
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "invalid params: name required"}
		}
		if s.Call == nil {
			return nil, &rpcError{Code: -32601, Message: "tools/call not supported"}
		}
		res, err := s.Call(ctx, p.Name, p.Arguments)
		if err != nil {
			return nil, &rpcError{Code: -32603, Message: err.Error()}
		}
		if res.Content == nil {
			res.Content = []Content{}
		}
		return res, nil
	case "resources/list":
		return map[string]any{"resources": []any{}}, nil
	case "prompts/list":
		return map[string]any{"prompts": []any{}}, nil
	}
	if len(m.ID) == 0 {
		return nil, nil // unknown notification (notifications/initialized, ...)
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + m.Method}
}
