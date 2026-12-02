package relay

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/patyhank/cc-engine/internal/ipc"
	"github.com/patyhank/cc-engine/internal/usage"
)

// statusDeadline bounds the whole relay: Claude Code waits for the statusLine
// command, so it must exit fast. stdinDeadline caps reading the JSON.
var (
	statusDeadline = 400 * time.Millisecond
	stdinDeadline  = 600 * time.Millisecond
)

// RunStatusLine is "cc-engine statusline <agent> [--session <id>]", the
// statusLine command of an agent. It prints a short status text to stdout
// and forwards the JSON to the GUI ("usage" IPC method); when the GUI is not
// running the report is appended to ~/.cce/usage.jsonl. It never fails the
// agent and never launches the GUI.
func RunStatusLine(args []string) error {
	return runStatusLine(args, os.Stdin, os.Stdout)
}

func runStatusLine(args []string, stdin io.Reader, stdout io.Writer) error {
	pos, session := parseArgs(args)
	agent := "claude"
	if len(pos) > 0 {
		agent = pos[0]
	}
	payload := readStdinWithin(stdin, stdinDeadline)
	now := time.Now()
	if agent == "claude" {
		if sm, err := usage.ParseClaudeStatusline(payload, now); err == nil {
			fmt.Fprintln(stdout, usage.FormatStatusLine(sm, now))
		}
	}
	if len(payload) == 0 {
		return nil
	}
	rep := usage.Report{Agent: agent, Session: session, Time: now, Payload: normalizePayload(payload)}
	ctx, cancel := context.WithTimeout(context.Background(), statusDeadline)
	defer cancel()
	if err := forwardUsage(ctx, rep); err != nil {
		_ = usage.AppendLog(rep)
	}
	return nil
}

func forwardUsage(ctx context.Context, r usage.Report) error {
	c, err := ipc.Dial(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Call(ctx, ipc.MethodUsage, ipc.UsageRequest{Agent: r.Agent, Session: r.Session, Time: r.Time, Payload: r.Payload}, nil)
}
