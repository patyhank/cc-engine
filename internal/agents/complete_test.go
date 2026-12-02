package agents

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

func u(in, out int) extapi.Usage { return extapi.Usage{InputTokens: in, OutputTokens: out} }

func TestParseOutput(t *testing.T) {
	cases := []struct {
		name  string
		agent model.AgentID
		in    string
		text  string
		usage extapi.Usage
		ref   string
		err   bool
	}{
		{"claude stream", model.AgentClaude, `{"type":"system","subtype":"init","session_id":"abc"}
{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"FINAL","session_id":"abc","usage":{"input_tokens":10,"cache_read_input_tokens":5,"cache_creation_input_tokens":1,"output_tokens":7}}
`, "FINAL", u(16, 7), "abc", false},
		{"claude json array", model.AgentClaude, `[{"type":"system"},{"type":"result","result":"R","usage":{"input_tokens":1,"output_tokens":2}}]`, "R", u(1, 2), "", false},
		{"claude error", model.AgentClaude, `{"type":"result","is_error":true,"result":"Credit balance too low"}`, "Credit balance too low", extapi.Usage{}, "", true},
		{"claude assistant fallback", model.AgentClaude, `{"type":"assistant","message":{"content":[{"type":"text","text":"only this"}]}}`, "only this", extapi.Usage{}, "", false},
		{"grok json", model.AgentGrok, `{"text":"hello","sessionId":"g1","stopReason":"end_turn","usage":{"input_tokens":812,"output_tokens":45}}`, "hello", u(812, 45), "g1", false},
		{"grok messages stream", model.AgentGrok, `{"type":"assistant","message":{"content":[{"type":"text","text":"partial"}]},"session_id":"g2"}
{"type":"result","subtype":"success","is_error":false,"result":"done","usage":{"input_tokens":3,"output_tokens":4},"session_id":"g2"}`, "done", u(3, 4), "g2", false},
		{"codex jsonl", model.AgentCodex, `{"type":"thread.started","thread_id":"th-1"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"i0","type":"reasoning","text":"hmm"}}
{"type":"item.completed","item":{"id":"i1","type":"agent_message","text":"answer"}}
{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":50,"output_tokens":9}}
`, "answer", u(100, 9), "th-1", false},
		{"codex failed", model.AgentCodex, `{"type":"turn.failed","error":{"message":"rate limited"}}`, "", extapi.Usage{}, "", true},
		{"codex legacy", model.AgentCodex, `{"id":"0","msg":{"type":"agent_message","message":"old"}}
{"id":"1","msg":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4,"output_tokens":5}}}}`, "old", u(4, 5), "", false},
		{"opencode", model.AgentOpenCode, `{"type":"step_start","sessionID":"ses_1","part":{"type":"step-start"}}
{"type":"text","sessionID":"ses_1","part":{"type":"text","text":"let me look"}}
{"type":"tool_use","sessionID":"ses_1","part":{"type":"tool","tool":"read"}}
{"type":"text","sessionID":"ses_1","part":{"type":"text","text":"The answer."}}
{"type":"step_finish","sessionID":"ses_1","part":{"type":"step-finish","tokens":{"input":20,"output":6,"reasoning":0,"cache":{"read":2,"write":0}}}}
`, "The answer.", u(22, 6), "ses_1", false},
		{"opencode error", model.AgentOpenCode, `{"type":"error","error":{"name":"APIError","data":{"message":"bad key"}}}`, "", extapi.Usage{}, "", true},
		{"agy gemini-style", model.AgentAgy, `{"type":"message","role":"assistant","content":"Hel","delta":true}
{"type":"message","role":"assistant","content":"lo","delta":true}
{"type":"result","status":"success","stats":{"input_tokens":8,"output_tokens":2}}`, "Hello", u(8, 2), "", false},
		{"plain text fallback", model.AgentAgy, "just text\n", "just text", extapi.Usage{}, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := ParseOutput(c.agent, c.in)
			if p.Text != c.text || p.Usage != c.usage || p.AgentRef != c.ref || (p.Err != "") != c.err {
				t.Errorf("got %+v", p)
			}
		})
	}
}

func TestComplete(t *testing.T) {
	var last Cmd
	reply := ""
	var lastMsg string
	run := func(ctx context.Context, c Cmd) (Result, error) {
		last = c
		for i, a := range c.Args {
			if a == "-o" && i+1 < len(c.Args) && lastMsg != "" {
				_ = os.WriteFile(c.Args[i+1], []byte(lastMsg), 0o600)
			}
		}
		return Result{Stdout: reply}, nil
	}
	cases := []struct {
		agent    model.AgentID
		reply    string
		lastMsg  string
		must     [][]string
		wantText string
	}{
		{model.AgentClaude, `{"type":"result","result":"ok-claude","usage":{"input_tokens":1,"output_tokens":2}}`, "",
			[][]string{{"-p", "--output-format", "stream-json", "--verbose"}, {"--permission-mode", "plan"}, {"--strict-mcp-config", "--no-session-persistence"}, {"--append-system-prompt", "be terse"}, {"--model", "opus"}},
			"ok-claude"},
		{model.AgentCodex, `{"type":"item.completed","item":{"type":"agent_message","text":"stream"}}`, "from-file",
			[][]string{{"exec", "--json", "--ephemeral", "--skip-git-repo-check"}, {"-c", `sandbox_mode="read-only"`}, {"-m", "opus"}},
			"from-file"},
		{model.AgentOpenCode, `{"type":"text","part":{"text":"ok-oc"}}`, "", [][]string{{"run", "--format", "json"}, {"-m", "opus"}}, "ok-oc"},
		{model.AgentGrok, `{"text":"ok-grok","usage":{"input_tokens":1,"output_tokens":1}}`, "", [][]string{{"--output-format", "json"}, {"--permission-mode", "plan"}, {"--rules", "be terse"}, {"-p"}}, "ok-grok"},
		{model.AgentAgy, `{"type":"result","result":"ok-agy"}`, "", [][]string{{"--mode", "plan"}, {"--output-format", "stream-json", "-p"}}, "ok-agy"},
	}
	for _, c := range cases {
		t.Run(string(c.agent), func(t *testing.T) {
			s := newTestService(t, run)
			reply, lastMsg = c.reply, c.lastMsg
			resp, err := s.Complete(context.Background(), extapi.CompleteRequest{
				Model: model.ModelRef(string(c.agent) + ":opus"), System: "be terse", Prompt: "hi", ReadOnly: true, JSON: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Text != c.wantText {
				t.Errorf("text %q", resp.Text)
			}
			for _, m := range c.must {
				if !hasSeq(last.Args, m...) {
					t.Errorf("args %q lack %q", last.Args, m)
				}
			}
			joined := strings.Join(last.Args, "\n")
			if !strings.Contains(joined, "valid JSON") || hasSeq(last.Args, "--mcp-config") {
				t.Errorf("prompt/JSON/mcp handling wrong: %q", last.Args)
			}
			if last.Dir == "" {
				t.Error("a temp dir should be used")
			}
			if _, err := os.Stat(last.Dir); !os.IsNotExist(err) {
				t.Error("temp dir should be cleaned up")
			}
		})
	}
}

func TestCompleteLongPromptStdin(t *testing.T) {
	var last Cmd
	s := newTestService(t, func(ctx context.Context, c Cmd) (Result, error) {
		last = c
		return Result{Stdout: `{"type":"result","result":"x"}`}, nil
	})
	long := strings.Repeat("p", maxArgPrompt+1)
	if _, err := s.Complete(context.Background(), extapi.CompleteRequest{Model: "claude:", Prompt: long}); err != nil {
		t.Fatal(err)
	}
	if last.Stdin != long || hasSeq(last.Args, "--model") {
		t.Errorf("stdin len %d, args %q", len(last.Stdin), last.Args)
	}
}

func TestCompleteErrors(t *testing.T) {
	s := newTestService(t, func(ctx context.Context, c Cmd) (Result, error) {
		return Result{Stderr: "auth failed", ExitCode: 1}, nil
	})
	if _, err := s.Complete(context.Background(), extapi.CompleteRequest{Model: "claude:opus", Prompt: "x"}); err == nil || !strings.Contains(err.Error(), "auth failed") {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.Complete(context.Background(), extapi.CompleteRequest{Model: "nope:x", Prompt: "x"}); err == nil {
		t.Fatal("unknown agent")
	}
}

func TestLiveComplete(t *testing.T) {
	if os.Getenv("CCE_LIVE") != "1" {
		t.Skip("set CCE_LIVE=1 (spends quota)")
	}
	ref := os.Getenv("CCE_LIVE_MODEL")
	if ref == "" {
		ref = "claude:haiku"
	}
	t.Setenv("CCE_HOME", t.TempDir())
	resp, err := New(Options{}).Complete(context.Background(), extapi.CompleteRequest{Model: model.ModelRef(ref), Prompt: "Reply with exactly: pong", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%q %+v", resp.Text, resp.Usage)
}
