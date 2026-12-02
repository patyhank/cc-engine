package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

func acpService(t *testing.T) *Service {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return New(Options{
		LookPath: func(f string) (string, error) { return filepath.Join("/bin", f), nil },
		GrokHome: filepath.Join(t.TempDir(), "nogrok"),
	})
}

func TestLaunchACP(t *testing.T) {
	s := acpService(t)
	for _, tc := range []struct {
		agent model.AgentID
		argv  []string
		env   string
		model string // expected in plan.ACP.Model
	}{
		{model.AgentAgy, []string{"agy", "acp", "--add-dir", "other"}, "", "gemini-x"},
		{model.AgentOpenCode, []string{"opencode", "acp"}, "OPENCODE_CONFIG_CONTENT=", "openai/gpt-5"},
		{model.AgentGrok, []string{"grok", "agent", "stdio", "-m", "grok-4.6"}, "", ""},
	} {
		t.Run(string(tc.agent), func(t *testing.T) {
			mdl := tc.model
			if tc.agent == model.AgentGrok {
				mdl = "grok-4.6"
			}
			plan, err := s.Launch(context.Background(), core.LaunchRequest{
				Agent: tc.agent, Model: mdl, Dir: "D:/proj", ExtraDirs: []string{"D:/other"}, Session: "s-acp1",
				Prompt: "do it", Images: []string{"D:/a.png"}, Resume: "r-1", Interactive: true,
				RelayExe: "D:/cce.exe", Task: "t-9", Depth: 1, Protocol: ProtocolACP,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer plan.Cleanup()
			var base []string
			for _, a := range plan.Argv {
				base = append(base, filepath.Base(a))
			}
			if strings.Join(base, " ") != strings.Join(tc.argv, " ") {
				t.Fatalf("argv %v want %v", base, tc.argv)
			}
			if plan.Protocol != "acp" || plan.ACP == nil {
				t.Fatalf("plan %+v", plan)
			}
			a := plan.ACP
			if a.Prompt != "do it" || a.Resume != "r-1" || len(a.Images) != 1 || a.Session != "s-acp1" || a.Model != tc.model {
				t.Fatalf("spec %+v", a)
			}
			if len(a.MCP) != 1 || a.MCP[0].Command != "D:/cce.exe" || strings.Join(a.MCP[0].Args, " ") != "mcp --session s-acp1" ||
				a.MCP[0].Env["CCE_SESSION"] != "s-acp1" || a.MCP[0].Env["CCE_TASK_ID"] != "t-9" {
				t.Fatalf("MCP must be injected through session/new: %+v", a.MCP)
			}
			joined := strings.Join(plan.Env, "\n")
			if tc.env == "" && strings.Contains(joined, "OPENCODE_CONFIG_CONTENT") {
				t.Fatalf("unexpected env %s", joined)
			}
			if tc.env != "" && !strings.Contains(joined, tc.env) {
				t.Fatalf("env %s", joined)
			}
			if strings.Contains(joined, "GROK_HOME=") {
				t.Fatal("ACP grok needs no GROK_HOME overlay")
			}
			if strings.Contains(strings.Join(plan.Argv, " "), "do it") {
				t.Fatal("the prompt travels inside the protocol, not on argv")
			}
		})
	}
}

func TestLaunchACPNeverTouchesAgyConfig(t *testing.T) {
	s := acpService(t)
	home := os.Getenv("HOME")
	plan, err := s.Launch(context.Background(), core.LaunchRequest{
		Agent: model.AgentAgy, Dir: "D:/p", Session: "s-agy", RelayExe: "D:/cce.exe", Protocol: ProtocolACP,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan.Cleanup()
	if _, err := os.Stat(filepath.Join(home, ".gemini")); err == nil {
		t.Fatal("agy config dir created: the ACP launch must not write any agy config")
	}
}

func TestLaunchACPRejectsNativeOnlyAgents(t *testing.T) {
	s := acpService(t)
	if _, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentClaude, Dir: "D:/p", Protocol: ProtocolACP}); err == nil {
		t.Fatal("claude has no ACP mode")
	}
}

func TestLaunchDefaultStaysNative(t *testing.T) {
	s := acpService(t)
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentOpenCode, Dir: "D:/p", Interactive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	if plan.Protocol != "" || plan.ACP != nil {
		t.Fatalf("%+v", plan)
	}
}

func TestUsesACP(t *testing.T) {
	for id, want := range map[model.AgentID]bool{model.AgentClaude: false, model.AgentCodex: false, model.AgentAgy: true, model.AgentOpenCode: true, model.AgentGrok: true} {
		if UsesACP(id) != want {
			t.Errorf("%s", id)
		}
	}
}
