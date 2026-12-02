package agents

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// completeTimeout applies when the caller's context has no deadline.
const completeTimeout = 15 * time.Minute

// Complete runs one prompt through an agent CLI headless and returns the final
// text and token usage parsed from its JSON output. No integration (MCP,
// hooks) is injected; ReadOnly maps to each CLI's plan/read-only/deny flags.
func (s *Service) Complete(ctx context.Context, req extapi.CompleteRequest) (extapi.CompleteResponse, error) {
	id, mdl, err := splitRef(req.Model)
	if err != nil {
		return extapi.CompleteResponse{}, err
	}
	bin, err := s.binPath(id)
	if err != nil {
		return extapi.CompleteResponse{}, err
	}
	if _, has := ctx.Deadline(); !has {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, completeTimeout)
		defer cancel()
	}
	sid := model.NewID("c")
	b := &buildIn{
		Bin: bin, RunDir: paths.RunDir(string(sid)), s: s,
		Complete: true, ReadOnly: req.ReadOnly, System: req.System, JSON: req.JSON,
	}
	b.Agent, b.Model, b.Prompt, b.Dir, b.Session = id, mdl, req.Prompt, req.Dir, sid
	defer b.cleanup()
	if b.Dir == "" {
		d, err := os.MkdirTemp("", "cce-complete-")
		if err != nil {
			return extapi.CompleteResponse{}, err
		}
		b.tmpDirs = append(b.tmpDirs, d)
		b.Dir = d
	}
	b.out.Dir = b.Dir
	if err := s.build(b); err != nil {
		return extapi.CompleteResponse{}, err
	}
	argv := b.out.Argv
	res, err := s.o.Run(ctx, Cmd{Name: argv[0], Args: argv[1:], Dir: b.Dir, Env: b.out.Env, Stdin: b.out.Stdin})
	if err != nil {
		return extapi.CompleteResponse{}, fmt.Errorf("agents: %s: %w", id, err)
	}
	p := ParseOutput(id, res.Stdout)
	if b.out.LastMsgFile != "" {
		if data, err := os.ReadFile(b.out.LastMsgFile); err == nil && strings.TrimSpace(string(data)) != "" {
			p.Text = strings.TrimSpace(string(data))
		}
	}
	if p.Err != "" || res.ExitCode != 0 || strings.TrimSpace(p.Text) == "" {
		if p.Err == "" && strings.TrimSpace(p.Text) != "" && res.ExitCode != 0 && id != model.AgentClaude {
			// some CLIs exit non-zero after emitting a usable answer; keep it
			return extapi.CompleteResponse{Text: p.Text, Usage: p.Usage}, nil
		}
		return extapi.CompleteResponse{}, completeError(id, res, p)
	}
	return extapi.CompleteResponse{Text: p.Text, Usage: p.Usage}, nil
}

func completeError(id model.AgentID, res Result, p Parsed) error {
	msg := p.Err
	if msg == "" {
		msg = strings.TrimSpace(res.Stderr)
	}
	if msg == "" {
		msg = "empty response"
	}
	if len(msg) > 600 {
		msg = msg[len(msg)-600:]
	}
	return errors.New("agents: " + string(id) + " (exit " + fmt.Sprint(res.ExitCode) + "): " + msg)
}
