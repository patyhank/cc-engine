package acp

import (
	"context"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/tasks"
	"github.com/patyhank/cc-engine/internal/transcript"
)

func TestRunnerHeadless(t *testing.T) {
	out := transcript.New(nil)
	var refs []string
	r := Runner{Output: out}
	proc, err := r.Start(context.Background(), fakePlan(t, "hello"), func(u tasks.Update) {
		if u.AgentRef != "" {
			refs = append(refs, u.AgentRef)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan tasks.Result, 1)
	go func() { done <- proc.Wait() }()
	select {
	case res := <-done:
		if res.Err != nil || res.Text != "Hello" || res.AgentRef != "sess-1" {
			t.Fatalf("result %+v", res)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("headless run did not finish")
	}
	if len(refs) == 0 || refs[0] != "sess-1" {
		t.Fatalf("agent ref updates %v", refs)
	}
	if len(out.List("s-proc", 0)) < 2 {
		t.Fatal("conversation must reach Output")
	}
}

func TestRunnerAutoApprovesPermissions(t *testing.T) {
	r := Runner{Output: transcript.New(nil)}
	proc, err := r.Start(context.Background(), fakePlan(t, "perm"), nil)
	if err != nil {
		t.Fatal(err)
	}
	res := proc.Wait()
	if res.Err != nil || res.Text != "outcome=selected:allow" {
		t.Fatalf("%+v", res)
	}
}

func TestRunnerKill(t *testing.T) {
	r := Runner{Output: transcript.New(nil)}
	proc, err := r.Start(context.Background(), fakePlan(t, "block"), nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	_ = proc.Kill()
	done := make(chan struct{})
	go func() { proc.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Kill must end Wait")
	}
}

type fakeFallback struct{ called bool }

func (f *fakeFallback) Start(context.Context, core.LaunchPlan, func(tasks.Update)) (tasks.Process, error) {
	f.called = true
	return nil, nil
}

func TestRunnerFallsBackForNativePlans(t *testing.T) {
	fb := &fakeFallback{}
	_, _ = Runner{Fallback: fb}.Start(context.Background(), core.LaunchPlan{Argv: []string{"x"}}, nil)
	if !fb.called {
		t.Fatal("native plans must go to the fallback runner")
	}
}
