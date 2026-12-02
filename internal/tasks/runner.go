package tasks

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"

	"github.com/patyhank/cc-engine/internal/procattr"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Update is streamed from a headless run.
type Update struct {
	AgentRef string // the CLI's own session id, once known
	Text     string // latest assistant text, if any
	// Permission is a request waiting for the user (the task becomes blocked);
	// PermissionDone is the id of a request that was answered or cancelled.
	Permission     *model.PermissionRequest
	PermissionDone model.ID
}

// Responder is implemented by processes that can surface permission
// requests (Update.Permission) and take the user's answer back.
type Responder interface {
	Respond(requestID, optionID string) error
}

// Result is the outcome of a headless run.
type Result struct {
	Text     string // final result text
	AgentRef string
	Err      error
}

// Process is a started headless run.
type Process interface {
	Wait() Result
	Kill() error
}

// Runner executes a LaunchPlan headlessly. Tests use fakes.
type Runner interface {
	Start(ctx context.Context, plan core.LaunchPlan, onUpdate func(Update)) (Process, error)
}

// ExecRunner runs plans with os/exec and parses JSON-lines output.
type ExecRunner struct{}

type execProc struct {
	cmd  *exec.Cmd
	done chan Result
	res  *Result
}

func (p *execProc) Wait() Result {
	if p.res == nil {
		r := <-p.done
		p.res = &r
	}
	return *p.res
}

func (p *execProc) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

// Start launches plan.Argv in plan.Dir.
func (ExecRunner) Start(ctx context.Context, plan core.LaunchPlan, onUpdate func(Update)) (Process, error) {
	cmd := procattr.Hide(exec.CommandContext(ctx, plan.Argv[0], plan.Argv[1:]...))
	cmd.Dir = plan.Dir
	cmd.Env = append(os.Environ(), plan.Env...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &execProc{cmd: cmd, done: make(chan Result, 1)}
	go func() {
		var res Result
		var plain string
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			ref, text, final := ParseStreamLine(line)
			if ref != "" {
				res.AgentRef = ref
			}
			if text != "" {
				res.Text = text
			}
			_ = final
			if !strings.HasPrefix(line, "{") {
				plain = line
			}
			if onUpdate != nil && (ref != "" || text != "") {
				onUpdate(Update{AgentRef: ref, Text: text})
			}
		}
		if res.Text == "" {
			res.Text = plain
		}
		if werr := cmd.Wait(); werr != nil {
			res.Err = werr
			if s := strings.TrimSpace(stderr.String()); s != "" {
				res.Err = &runError{werr, s}
			}
		}
		p.done <- res
	}()
	return p, nil
}

type runError struct {
	err    error
	stderr string
}

func (e *runError) Error() string { return e.err.Error() + ": " + e.stderr }
func (e *runError) Unwrap() error { return e.err }

// ParseStreamLine extracts the agent session id and assistant text from one
// JSON line of claude stream-json, codex exec --json or opencode output.
// final is true for a terminal "result" record. Unknown shapes return zeros.
func ParseStreamLine(line string) (ref, text string, final bool) {
	var m map[string]any
	if json.Unmarshal([]byte(line), &m) != nil {
		return "", "", false
	}
	str := func(v any) string { s, _ := v.(string); return s }
	for _, k := range []string{"session_id", "sessionID", "thread_id", "sessionId"} {
		if s := str(m[k]); s != "" {
			ref = s
			break
		}
	}
	if s := str(m["result"]); s != "" && str(m["type"]) == "result" {
		return ref, s, true
	}
	if msg, ok := m["message"].(map[string]any); ok { // claude assistant
		if parts, ok := msg["content"].([]any); ok {
			var sb strings.Builder
			for _, p := range parts {
				if pm, ok := p.(map[string]any); ok && str(pm["type"]) == "text" {
					sb.WriteString(str(pm["text"]))
				}
			}
			text = sb.String()
		}
	}
	if item, ok := m["item"].(map[string]any); ok { // codex
		if t := str(item["type"]); t == "agent_message" || t == "assistant_message" {
			text = str(item["text"])
		}
	}
	if part, ok := m["part"].(map[string]any); ok && text == "" { // opencode
		text = str(part["text"])
	}
	return ref, text, false
}
