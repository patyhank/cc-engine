package acp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/tasks"
)

// Runner implements tasks.Runner for plans with Protocol "acp": the agent runs
// over ACP, its conversation lands in Output under the plan's session id, and
// the process ends when the prompt turn does. Other plans go to Fallback.
// Permission requests are auto-approved (allow once): nobody watches a
// headless task.
type Runner struct {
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

var _ tasks.Runner = Runner{}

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
		Session: spec.Session, Output: r.Output, Bus: r.Bus, Log: r.Log, Version: r.Version, AutoApprove: true,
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
