package hooks

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/pkg/model"
)

func TestNormalize(t *testing.T) {
	cases := []struct {
		name, agent, event, raw string
		want                    model.HookEvent
	}{
		{"claude pretool", "claude", "PreToolUse",
			`{"session_id":"abc","transcript_path":"/t.jsonl","cwd":"/w","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"ls"}}`,
			model.HookEvent{Agent: "claude", Name: PreToolUse, AgentRef: "abc", Transcript: "/t.jsonl", Cwd: "/w", Tool: "Bash"}},
		{"claude prompt", "claude", "UserPromptSubmit",
			`{"session_id":"abc","prompt":"fix it"}`,
			model.HookEvent{Agent: "claude", Name: UserPromptSubmit, AgentRef: "abc", Prompt: "fix it"}},
		{"claude notification", "claude", "Notification",
			`{"session_id":"abc","message":"Claude needs your permission to use Bash"}`,
			model.HookEvent{Agent: "claude", Name: Notification, AgentRef: "abc", Message: "Claude needs your permission to use Bash"}},
		{"codex stop", "codex", "stop",
			`{"session_id":"019a","cwd":"C:\\w","hook_event_name":"Stop","last_assistant_message":"done"}`,
			model.HookEvent{Agent: "codex", Name: Stop, AgentRef: "019a", Cwd: "C:\\w", Message: "done"}},
		{"grok pre_tool_use", "grok", "",
			`{"hookEventName":"pre_tool_use","hook_event_name":"PreToolUse","sessionId":"g1","cwd":"/p","workspaceRoot":"/p","toolName":"run_terminal_command","toolInput":{"command":"npm test"}}`,
			model.HookEvent{Agent: "grok", Name: PreToolUse, AgentRef: "g1", Cwd: "/p", Tool: "run_terminal_command"}},
		{"grok camel event", "grok", "beforeSubmitPrompt", `{"sessionId":"g1","prompt":"hi"}`,
			model.HookEvent{Agent: "grok", Name: UserPromptSubmit, AgentRef: "g1", Prompt: "hi"}},
		{"opencode idle", "opencode", "session.idle",
			`{"type":"session.idle","properties":{"sessionID":"ses_1"},"cwd":"/o"}`,
			model.HookEvent{Agent: "opencode", Name: Stop, AgentRef: "ses_1", Cwd: "/o"}},
		{"opencode tool", "opencode", "tool.execute.before", `{"tool":"bash","sessionID":"ses_1"}`,
			model.HookEvent{Agent: "opencode", Name: PreToolUse, AgentRef: "ses_1", Tool: "bash"}},
		{"agy start", "agy", "SessionStart", `{"session_id":"a1","cwd":"/a"}`,
			model.HookEvent{Agent: "agy", Name: SessionStart, AgentRef: "a1", Cwd: "/a"}},
		{"event from payload", "claude", "", `{"hook_event_name":"SessionEnd","session_id":"x"}`,
			model.HookEvent{Agent: "claude", Name: SessionEnd, AgentRef: "x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Normalize(c.agent, c.event, []byte(c.raw))
			if !json.Valid(got.Raw) {
				t.Fatalf("raw invalid: %s", got.Raw)
			}
			got.Raw = nil
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestNormalizeMalformed(t *testing.T) {
	ev := Normalize("claude", "Stop", []byte("not json"))
	if ev.Name != Stop || string(ev.Raw) != `"not json"` {
		t.Fatalf("%+v %s", ev, ev.Raw)
	}
	ev = Normalize("claude", "Weird", nil)
	if ev.Name != "Weird" || string(ev.Raw) != "{}" {
		t.Fatalf("%+v %s", ev, ev.Raw)
	}
}

func TestClaudeSettings(t *testing.T) {
	b, err := BuildClaudeSettings(`C:\Users\me\cc-engine.exe`, "s-1")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type, Command string
				Timeout       int
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	for _, ev := range Events {
		g := s.Hooks[ev]
		if len(g) != 1 || len(g[0].Hooks) != 1 {
			t.Fatalf("%s: %+v", ev, g)
		}
		h := g[0].Hooks[0]
		want := `"C:/Users/me/cc-engine.exe" hook claude ` + ev + ` --session s-1`
		if h.Type != "command" || h.Command != want || h.Timeout == 0 {
			t.Errorf("%s: %+v", ev, h)
		}
	}
	var sl struct {
		StatusLine struct{ Type, Command string } `json:"statusLine"`
	}
	_ = json.Unmarshal(b, &sl)
	if sl.StatusLine.Type != "command" || sl.StatusLine.Command != `"C:/Users/me/cc-engine.exe" statusline claude --session s-1` {
		t.Errorf("statusLine: %+v", sl.StatusLine)
	}
	if s.Hooks[PreToolUse][0].Matcher != "*" {
		t.Error("tool hooks need a matcher")
	}
	if _, err := BuildClaudeSettings("", "s"); err == nil {
		t.Error("empty exe must fail")
	}
	if _, err := BuildClaudeSettings("x", "a b"); err == nil {
		t.Error("bad session must fail")
	}
}

func TestOtherBuilders(t *testing.T) {
	for _, f := range []func(string, string) ([]byte, error){BuildAgySettings, BuildGrokHooks} {
		b, err := f("/bin/cce", "s")
		if err != nil || !json.Valid(b) || !strings.Contains(string(b), "hook ") {
			t.Fatalf("%s %v", b, err)
		}
	}
	args, err := BuildCodexArgs("/bin/cce", "s")
	if err != nil || len(args) != 2*len(Events)+1 || args[0] != "-c" || !strings.HasPrefix(args[1], "hooks.SessionStart=") {
		t.Fatalf("%v %v", args, err)
	}
	js, err := BuildOpenCodePlugin("/bin/cce", "s")
	if err != nil || !strings.Contains(js, `"/bin/cce"`) {
		t.Fatal(js, err)
	}
}
