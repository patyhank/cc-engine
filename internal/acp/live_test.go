package acp

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/agents"
	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

// TestLiveInitializeAndNewSession starts each installed ACP agent, negotiates
// the protocol and creates a session. It never sends a prompt, so it spends no
// quota. Run with CCE_LIVE=1.
func TestLiveInitializeAndNewSession(t *testing.T) {
	if os.Getenv("CCE_LIVE") != "1" {
		t.Skip("set CCE_LIVE=1 to run against the real agent CLIs")
	}
	t.Setenv("CCE_HOME", t.TempDir())
	svc := agents.New(agents.Options{})
	for _, id := range []model.AgentID{model.AgentAgy, model.AgentOpenCode, model.AgentGrok} {
		id := id
		t.Run(string(id), func(t *testing.T) {
			bin := map[model.AgentID]string{model.AgentAgy: "agy", model.AgentOpenCode: "opencode", model.AgentGrok: "grok"}[id]
			if _, err := exec.LookPath(bin); err != nil {
				t.Skip(bin, "not installed")
			}
			plan, err := svc.Launch(context.Background(), core.LaunchRequest{Agent: id, Dir: t.TempDir(), Session: model.NewID("s"), Protocol: "acp"})
			if err != nil {
				t.Fatal(err)
			}
			s := NewSession(Options{Session: "s-live", Agent: id})
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			if err := s.Start(ctx, plan); err != nil {
				t.Fatalf("%v\nstderr: %s", err, s.Stderr(10))
			}
			defer s.Close()
			st := s.State()
			t.Logf("%s: agent=%q ref=%q modes=%d models=%d loadSession=%v", id, st.AgentName, st.AgentRef, len(st.Modes), len(st.Models), s.client.Caps.LoadSession)
			if st.AgentRef == "" {
				t.Fatal("no session id")
			}
		})
	}
}
