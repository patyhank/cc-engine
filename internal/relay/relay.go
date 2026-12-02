// Package relay implements the two hidden entry points agents call:
// "cc-engine mcp" (stdio MCP server) and "cc-engine hook <agent> <event>".
// They only forward to the running GUI over internal/ipc; hook events are
// appended to ~/.cce/inbox.jsonl when the GUI is not running, MCP calls that
// need the GUI launch it.
//
// OWNER: agent "bridge". See docs/PLAN.md §1, §2.1, §7.
package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/hooks"
	"github.com/patyhank/cc-engine/internal/ipc"
	"github.com/patyhank/cc-engine/internal/mcp"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Test seams.
var (
	launchGUI    = startGUI
	launchWait   = 10 * time.Second
	hookDeadline = 1500 * time.Millisecond
)

// parseArgs splits positional args from --session <id> / --session=<id>.
func parseArgs(args []string) (pos []string, session string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--session" && i+1 < len(args):
			session = args[i+1]
			i++
		case strings.HasPrefix(a, "--session="):
			session = strings.TrimPrefix(a, "--session=")
		default:
			pos = append(pos, a)
		}
	}
	if session == "" {
		session = os.Getenv("CCE_SESSION")
	}
	return pos, session
}

// ------------------------------------------------------------------ MCP

// RunMCP serves MCP over stdio. args: [--session <id>].
func RunMCP(args []string) error {
	_, session := parseArgs(args)
	return runMCP(context.Background(), session, os.Stdin, os.Stdout)
}

// guiConn keeps one lazily re-established connection to the GUI.
type guiConn struct {
	mu sync.Mutex
	c  *ipc.Client
}

// get returns a live client, launching the GUI when none is running.
func (g *guiConn) get(ctx context.Context) (*ipc.Client, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.c != nil {
		return g.c, nil
	}
	c, err := ipc.Dial(ctx)
	if err != nil {
		if lerr := launchGUI(); lerr != nil {
			return nil, fmt.Errorf("cc-engine GUI is not running and could not be started: %w", lerr)
		}
		deadline := time.Now().Add(launchWait)
		for {
			if c, err = ipc.Dial(ctx); err == nil {
				break
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				return nil, fmt.Errorf("cc-engine GUI did not come up: %w", err)
			}
			select {
			case <-time.After(250 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	g.c = c
	return c, nil
}

func (g *guiConn) drop(c *ipc.Client) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.c == c {
		g.c = nil
		_ = c.Close()
	}
}

// call performs one RPC, reconnecting once after a transport failure.
func (g *guiConn) call(ctx context.Context, method string, params, out any) error {
	for attempt := 0; ; attempt++ {
		c, err := g.get(ctx)
		if err != nil {
			return err
		}
		err = c.Call(ctx, method, params, out)
		if err == nil || ipc.IsRPCError(err) || ctx.Err() != nil || attempt > 0 {
			return err
		}
		g.drop(c)
	}
}

func runMCP(ctx context.Context, session string, in io.Reader, out io.Writer) error {
	g := &guiConn{}
	defer func() {
		if g.c != nil {
			_ = g.c.Close()
		}
	}()
	// Connect eagerly so the GUI starts with the agent; failures are not
	// fatal, tool calls retry and report errors to the model.
	cctx, cancel := context.WithTimeout(ctx, launchWait+2*time.Second)
	if _, err := g.get(cctx); err != nil {
		fmt.Fprintln(os.Stderr, "cc-engine mcp:", err)
	}
	cancel()

	srv := &mcp.Server{
		Name: "cc-engine",
		Tools: func(ctx context.Context) ([]mcp.Tool, error) {
			var tools []mcp.Tool
			if err := g.call(ctx, ipc.MethodMCPTools, map[string]string{"session": session}, &tools); err != nil {
				return nil, err
			}
			return tools, nil
		},
		Call: func(ctx context.Context, name string, args json.RawMessage) (mcp.Result, error) {
			var res mcp.Result
			req := ipc.CallRequest{Session: session, Name: name, Arguments: args}
			if err := g.call(ctx, ipc.MethodMCPCall, req, &res); err != nil {
				return mcp.ErrorResult("cc-engine: " + err.Error()), nil
			}
			return res, nil
		},
	}
	return srv.Serve(ctx, in, out)
}

// ------------------------------------------------------------------ hooks

// RunHook relays one hook event. args: <agent> <event> [--session <id>].
// It never blocks the agent for long and never fails the agent: events that
// cannot reach the GUI go to the inbox; a block decision from the GUI is
// printed as JSON on stdout (exit 0, which every supported agent honours).
func RunHook(args []string) error {
	return runHook(args, os.Stdin, os.Stdout)
}

func runHook(args []string, stdin io.Reader, stdout io.Writer) error {
	pos, session := parseArgs(args)
	if len(pos) < 1 {
		return nil // nothing sensible to do; do not break the agent
	}
	agent := pos[0]
	event := ""
	if len(pos) > 1 {
		event = pos[1]
	}
	payload := readStdin(stdin)

	ctx, cancel := context.WithTimeout(context.Background(), hookDeadline)
	defer cancel()
	res, err := forwardHook(ctx, ipc.HookRequest{Agent: agent, Event: event, Session: session, Payload: normalizePayload(payload)})
	if err != nil {
		appendInbox(agent, event, session, payload)
		return nil
	}
	if len(res) > 0 && string(res) != "null" {
		_, _ = stdout.Write(append([]byte(res), '\n'))
	}
	return nil
}

func forwardHook(ctx context.Context, req ipc.HookRequest) (json.RawMessage, error) {
	c, err := ipc.Dial(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var res json.RawMessage
	if err := c.Call(ctx, ipc.MethodHook, req, &res); err != nil {
		return nil, err
	}
	return res, nil
}

// readStdin reads the hook payload without hanging on an interactive tty.
func readStdin(r io.Reader) []byte { return readStdinWithin(r, hookDeadline) }

// readStdinWithin is readStdin with an explicit deadline.
func readStdinWithin(r io.Reader, deadline time.Duration) []byte {
	if f, ok := r.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			return nil
		}
	}
	ch := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(io.LimitReader(r, 32<<20))
		ch <- b
	}()
	select {
	case b := <-ch:
		return b
	case <-time.After(deadline):
		return nil
	}
}

func normalizePayload(b []byte) json.RawMessage {
	t := strings.TrimSpace(string(b))
	switch {
	case t == "":
		return json.RawMessage("{}")
	case json.Valid([]byte(t)):
		return json.RawMessage(t)
	}
	q, _ := json.Marshal(t)
	return q
}

// appendInbox stores the event for the GUI to replay at startup.
func appendInbox(agent, event, session string, payload []byte) {
	he := hooks.Normalize(agent, event, payload)
	data, _ := json.Marshal(he)
	ev := model.Event{
		ID:      model.NewID("e"),
		Kind:    model.EvHook,
		Time:    time.Now().UTC(),
		Session: model.ID(session),
		Source:  "hook:" + agent,
		Data:    data,
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return
	}
	f, err := os.OpenFile(paths.Inbox(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n')) // single append keeps lines intact
}

// startGUI launches this executable with no arguments, detached.
func startGUI() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe == "" {
		return errors.New("cannot locate own executable")
	}
	cmd := exec.Command(exe)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
