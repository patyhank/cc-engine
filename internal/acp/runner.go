package acp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/tasks"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Runner implements tasks.Runner for plans with Protocol "acp": the agent runs
// over ACP, its conversation lands in Output under the plan's session id, and
// the process ends when the prompt turn does. Other plans go to Fallback.
// Permission requests: a task in an isolated worktree (Isolated reports true
// for its session id) is auto-approved (allow once), since the worktree
// contains the damage. Any other task surfaces the request through
// tasks.Update.Permission and waits for Respond (the process implements
// tasks.Responder).
type Runner struct {
	// Isolated reports whether the task of a session runs in an isolated
	// worktree (nil: never).
	Isolated func(session model.ID) bool

	Fallback tasks.Runner // for native plans (default tasks.ExecRunner)
	Output   core.Output
	Bus      core.Bus
	Log      *slog.Logger
	Version  string
}

type runProc struct {
	s    *Session
	done chan tasks.Result
	res  *tasks.Result
	once sync.Once
}

func (p *runProc) Wait() tasks.Result {
	p.once.Do(func() { r := <-p.done; p.res = &r })
	return *p.res
}

func (p *runProc) Kill() error {
	p.s.Close()
	return nil
}

// Respond answers a surfaced permission request (tasks.Responder).
func (p *runProc) Respond(requestID, optionID string) error {
	return p.s.Respond(requestID, optionID)
}

var _ tasks.Runner = Runner{}
var _ tasks.Responder = (*runProc)(nil)

// Start implements tasks.Runner.
func (r Runner) Start(ctx context.Context, plan core.LaunchPlan, onUpdate func(tasks.Update)) (tasks.Process, error) {
	if plan.Protocol != "acp" || plan.ACP == nil {
		fb := r.Fallback
		if fb == nil {
			fb = tasks.ExecRunner{}
		}
		return fb.Start(ctx, plan, onUpdate)
	}
	if plan.ACP.Prompt == "" && len(plan.ACP.Images) == 0 {
		return nil, errors.New("acp: headless run needs a prompt")
	}
	spec := *plan.ACP
	plan.Cleanup = nil // the task engine runs the plan's cleanup after Wait
	proc := &runProc{done: make(chan tasks.Result, 1)}
	var once sync.Once
	finish := func(res tasks.Result) { once.Do(func() { proc.done <- res }) }
	sess := NewSession(Options{
		Session: spec.Session, Output: r.Output, Bus: r.Bus, Log: r.Log, Version: r.Version, AutoApprove: r.Isolated != nil && r.Isolated(spec.Session),
		OnPermission: func(v PermissionView, resolved bool, chosen string) {
			if onUpdate == nil {
				return
			}
			if resolved {
				onUpdate(tasks.Update{PermissionDone: model.ID(v.ID)})
				return
			}
			req := model.PermissionRequest{ID: model.ID(v.ID), Title: v.Title, Kind: v.Kind, Detail: v.Detail, Created: time.Now()}
			for _, o := range v.Options {
				req.Options = append(req.Options, model.PermissionOption{OptionID: o.OptionID, Name: o.Name, Kind: o.Kind})
			}
			onUpdate(tasks.Update{Permission: &req})
		},
		OnAgentRef: func(id string) {
			if onUpdate != nil {
				onUpdate(tasks.Update{AgentRef: id})
			}
		},
		OnTurnEnd: func(stop string, err error) {
			res := tasks.Result{Err: err, Text: proc.s.LastText(), AgentRef: proc.s.AgentRef()}
			if onUpdate != nil && res.Text != "" {
				onUpdate(tasks.Update{Text: res.Text})
			}
			go func() { // Close waits for the process; never block the turn goroutine on it
				proc.s.Close()
				finish(res)
			}()
		},
		OnExit: func(code int) {
			finish(tasks.Result{Err: fmt.Errorf("agent exited with code %d", code)})
		},
	})
	proc.s = sess
	if err := sess.Start(ctx, plan); err != nil {
		return nil, err
	}
	return proc, nil
}
