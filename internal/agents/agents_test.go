package agents

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

const relay = "/opt/cce/cc-engine"

func newTestService(t *testing.T, run Runner) *Service {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	home := t.TempDir() // agy's mcp_config.json lives under HOME: never touch the real one
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	return New(Options{
		LookPath: func(f string) (string, error) { return "/bin/" + f, nil },
		Run:      run,
		GrokHome: filepath.Join(t.TempDir(), "nogrok"),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func hasSeq(argv []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(argv); i++ {
		if reflect.DeepEqual(argv[i:i+len(seq)], seq) {
			return true
		}
	}
	return false
}

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func TestLaunchArgv(t *testing.T) {
	s := newTestService(t, nil)
	base := core.LaunchRequest{
		Session: "s-abc", Dir: "/work/api", ExtraDirs: []string{"/work/web", "/work/docs"},
		Prompt: "fix it", Images: []string{"/img/a.png"}, RelayExe: relay,
	}
	type tc struct {
		name   string
		agent  model.AgentID
		mod    func(*core.LaunchRequest)
		must   [][]string // contiguous subsequences that must appear
		absent []string
		last   []string // exact tail of argv
	}
	cases := []tc{
		{name: "claude interactive", agent: model.AgentClaude, mod: func(r *core.LaunchRequest) { r.Interactive = true; r.Model = "opus"; r.Resume = "uuid-1" },
			must:   [][]string{{"--model", "opus"}, {"--add-dir", "/work/web"}, {"--add-dir", "/work/docs"}, {"-r", "uuid-1"}, {"--mcp-config"}, {"--settings"}},
			absent: []string{"-p", "stream-json"},
			last:   []string{"--", "fix it\n\n@/img/a.png"}},
		{name: "claude headless", agent: model.AgentClaude, mod: func(r *core.LaunchRequest) {},
			must: [][]string{{"-p", "--output-format", "stream-json", "--verbose"}, {"--add-dir", "/work/web"}}},
		{name: "codex interactive", agent: model.AgentCodex, mod: func(r *core.LaunchRequest) { r.Interactive = true; r.Model = "gpt-x" },
			must: [][]string{
				{"-m", "gpt-x"}, {"-c", `mcp_servers.cc-engine.command="/opt/cce/cc-engine"`},
				{"-c", `mcp_servers.cc-engine.args=["mcp","--session","s-abc"]`},
				{"-c", `notify=["/opt/cce/cc-engine","hook","codex","Stop"]`},
				{"--add-dir", "/work/web"}, {"-i", "/img/a.png"}},
			absent: []string{"exec", "resume", "--json"},
			last:   []string{"--", "fix it"}},
		{name: "codex headless resume", agent: model.AgentCodex, mod: func(r *core.LaunchRequest) { r.Resume = "thread-9" },
			must:   [][]string{{"exec", "resume", "--json"}, {"-c", `sandbox_workspace_write.writable_roots=["/work/web","/work/docs"]`}},
			absent: []string{"--add-dir"},
			last:   []string{"--", "thread-9", "fix it"}},
		{name: "opencode headless", agent: model.AgentOpenCode, mod: func(r *core.LaunchRequest) { r.Model = "openai/gpt-5"; r.Resume = "ses_1" },
			must: [][]string{{"run", "--format", "json"}, {"-m", "openai/gpt-5"}, {"-s", "ses_1"}, {"-f", "/img/a.png"}},
			last: []string{"-f", "/img/a.png", "fix it\n\n(Other folders of this project you may read and edit: /work/web, /work/docs)"}},
		{name: "opencode interactive", agent: model.AgentOpenCode, mod: func(r *core.LaunchRequest) { r.Interactive = true; r.Model = "openai/gpt-5" },
			must:   [][]string{{"--prompt", "fix it\n\n@/img/a.png"}},
			absent: []string{"run", "-m"}},
		{name: "grok interactive", agent: model.AgentGrok, mod: func(r *core.LaunchRequest) { r.Interactive = true; r.Model = "grok-4.6"; r.Resume = "g-1" },
			must:   [][]string{{"-m", "grok-4.6"}, {"-r", "g-1"}},
			absent: []string{"-p", "--output-format"}},
		{name: "grok headless", agent: model.AgentGrok, mod: func(r *core.LaunchRequest) {},
			must: [][]string{{"--output-format", "streaming-messages-json"}, {"--cwd", "/work/api"}, {"-p"}}},
		{name: "agy interactive", agent: model.AgentAgy, mod: func(r *core.LaunchRequest) { r.Interactive = true; r.Model = "gemini-4-neon-high"; r.Resume = "c-1" },
			must:   [][]string{{"--model", "gemini-4-neon-high"}, {"--add-dir", "/work/web"}, {"--conversation", "c-1"}, {"-i"}},
			absent: []string{"-p"}},
		{name: "agy headless", agent: model.AgentAgy, mod: func(r *core.LaunchRequest) {},
			must: [][]string{{"--output-format", "stream-json", "-p"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := base
			req.Agent = c.agent
			c.mod(&req)
			plan, err := s.Launch(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			defer plan.Cleanup()
			if plan.Argv[0] != "/bin/"+string(c.agent) || plan.Dir != "/work/api" {
				t.Fatalf("argv0/dir = %q %q", plan.Argv[0], plan.Dir)
			}
			for _, m := range c.must {
				if !hasSeq(plan.Argv, m...) {
					t.Errorf("argv %q lacks %q", plan.Argv, m)
				}
			}
			for _, a := range c.absent {
				for _, got := range plan.Argv {
					if got == a {
						t.Errorf("argv %q should not contain %q", plan.Argv, a)
					}
				}
			}
			if c.last != nil && !hasSeq(plan.Argv[len(plan.Argv)-len(c.last):], c.last...) {
				t.Errorf("argv tail = %q, want %q", plan.Argv[len(plan.Argv)-len(c.last):], c.last)
			}
			if envMap(plan.Env)["CCE_SESSION"] != "s-abc" {
				t.Errorf("env = %q", plan.Env)
			}
		})
	}
}

func TestLaunchTaskEnv(t *testing.T) {
	s := newTestService(t, nil)
	ctx := WithTask(context.Background(), "t-1", 2)
	plan, err := s.Launch(ctx, core.LaunchRequest{Agent: model.AgentAgy, Session: "s-x", Dir: "/w", Interactive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	e := envMap(plan.Env)
	if e["CCE_TASK_ID"] != "t-1" || e["CCE_DEPTH"] != "2" || e["CCE_SESSION"] != "s-x" {
		t.Fatalf("env = %v", e)
	}
}

func TestClaudeFilesAndCleanup(t *testing.T) {
	s := newTestService(t, nil)
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentClaude, Session: "s-c", Dir: "/w", Interactive: true, RelayExe: `C:\Apps\cc-engine.exe`})
	if err != nil {
		t.Fatal(err)
	}
	dir := paths.RunDir("s-c")
	mcp, _ := os.ReadFile(filepath.Join(dir, "mcp.json"))
	for _, want := range []string{`"cc-engine"`, `"mcp"`, `"--session"`, `"s-c"`, `C:\\Apps\\cc-engine.exe`} {
		if !strings.Contains(string(mcp), want) {
			t.Errorf("mcp.json lacks %s:\n%s", want, mcp)
		}
	}
	set, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	if !strings.Contains(string(set), `\"C:/Apps/cc-engine.exe\" hook claude PreToolUse`) {
		t.Errorf("settings.json hook command wrong:\n%s", set)
	}
	plan.Cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("run dir should be gone: %v", err)
	}
}

func TestNoRelayNoIntegration(t *testing.T) {
	s := newTestService(t, nil)
	for _, id := range model.AllAgents {
		plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: id, Session: "s-n", Dir: "/w", Interactive: true, Prompt: "hi"})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range plan.Argv {
			if strings.Contains(a, "mcp") || strings.Contains(a, "settings") {
				t.Errorf("%s: unexpected integration arg %q", id, a)
			}
		}
		for _, e := range plan.Env {
			if strings.HasPrefix(e, "OPENCODE_CONFIG_CONTENT") || strings.HasPrefix(e, "GROK_HOME") {
				t.Errorf("%s: unexpected env %q", id, e)
			}
		}
		plan.Cleanup()
	}
}

func TestOpenCodeConfigEnv(t *testing.T) {
	s := newTestService(t, nil)
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentOpenCode, Session: "s-o", Dir: "/w", ExtraDirs: []string{"/x"}, Interactive: true, Model: "a/b", RelayExe: relay})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	cfg := envMap(plan.Env)["OPENCODE_CONFIG_CONTENT"]
	for _, want := range []string{`"mcp":{"cc-engine":{`, `"command":["/opt/cce/cc-engine","mcp","--session","s-o"]`, `"model":"a/b"`, `"/x/**":"allow"`, `"plugin":["file://`} {
		if !strings.Contains(cfg, want) {
			t.Errorf("config lacks %s: %s", want, cfg)
		}
	}
	if _, err := os.Stat(filepath.Join(paths.RunDir("s-o"), "opencode-plugin.js")); err != nil {
		t.Error(err)
	}
}

func TestLongPromptUsesFile(t *testing.T) {
	s := newTestService(t, nil)
	long := strings.Repeat("x", maxArgPrompt+10)
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentClaude, Session: "s-l", Dir: "/w", Interactive: true, Prompt: long})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	if tail := plan.Argv[len(plan.Argv)-1]; len(tail) > 500 || !strings.Contains(tail, "prompt.md") {
		t.Fatalf("prompt not replaced by pointer: %.120s", tail)
	}
	data, _ := os.ReadFile(filepath.Join(paths.RunDir("s-l"), "prompt.md"))
	if string(data) != long {
		t.Fatal("prompt.md content mismatch")
	}
}

func TestGrokOverlay(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	home := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(home, "auth.json"), []byte("SECRET"), 0o600))
	must(os.WriteFile(filepath.Join(home, "auth.json.lock"), nil, 0o600))
	must(os.WriteFile(filepath.Join(home, "config.toml"), []byte("[models]\ndefault = \"grok-4.6\""), 0o600))
	must(os.MkdirAll(filepath.Join(home, "sessions"), 0o755))
	must(os.MkdirAll(filepath.Join(home, "hooks"), 0o755))
	must(os.WriteFile(filepath.Join(home, "hooks", "mine.json"), []byte("{}"), 0o600))

	s := New(Options{LookPath: func(f string) (string, error) { return "/bin/" + f, nil }, GrokHome: home})
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentGrok, Session: "s-g", Dir: "/w", Interactive: true, RelayExe: relay})
	if err != nil {
		t.Fatal(err)
	}
	ov := envMap(plan.Env)["GROK_HOME"]
	if ov == "" || !strings.HasPrefix(ov, paths.RunDir("s-g")) {
		t.Fatalf("GROK_HOME = %q", ov)
	}
	cfg, _ := os.ReadFile(filepath.Join(ov, "config.toml"))
	if !strings.Contains(string(cfg), "[models]") || !strings.Contains(string(cfg), "[mcp_servers.cc-engine]") || !strings.Contains(string(cfg), `args = ["mcp","--session","s-g"]`) {
		t.Errorf("config.toml:\n%s", cfg)
	}
	if data, err := os.ReadFile(filepath.Join(ov, "auth.json")); err != nil || string(data) != "SECRET" {
		t.Errorf("auth.json not reachable through overlay: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ov, "auth.json.lock")); err == nil {
		t.Error("lock files must not be linked")
	}
	if _, err := os.Stat(filepath.Join(ov, "sessions")); err != nil {
		t.Errorf("sessions not linked: %v", err)
	}
	for _, f := range []string{"mine.json", "cc-engine.json"} {
		if _, err := os.Stat(filepath.Join(ov, "hooks", f)); err != nil {
			t.Errorf("hooks/%s: %v", f, err)
		}
	}
	plan.Cleanup()
	// the real home must be untouched
	if _, err := os.Stat(filepath.Join(home, "auth.json")); err != nil {
		t.Fatal("cleanup damaged the real grok home")
	}
	if _, err := os.Stat(filepath.Join(home, "sessions")); err != nil {
		t.Fatal("cleanup damaged the real grok home sessions")
	}
	if entries, _ := os.ReadDir(home); len(entries) != 5 {
		t.Errorf("real home entries changed: %v", entries)
	}
	if _, err := os.Stat(ov); !os.IsNotExist(err) {
		t.Error("overlay should be removed")
	}
}

func TestGrokOverlayMissingHomeLaunchesWithoutMCP(t *testing.T) {
	s := newTestService(t, nil) // GrokHome points at a non-existent dir
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentGrok, Session: "s-g2", Dir: "/w", Interactive: true, RelayExe: relay})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	if _, ok := envMap(plan.Env)["GROK_HOME"]; ok {
		t.Fatal("GROK_HOME must not be set when the overlay failed")
	}
}

func TestLaunchErrors(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	s := New(Options{LookPath: func(string) (string, error) { return "", os.ErrNotExist }})
	if _, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentClaude}); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.Launch(context.Background(), core.LaunchRequest{Agent: "nope"}); err == nil {
		t.Fatal("unknown agent should fail")
	}
}

func TestLoginArgv(t *testing.T) {
	s := newTestService(t, nil)
	want := map[model.AgentID][]string{
		model.AgentClaude:   {"/bin/claude", "auth", "login"},
		model.AgentCodex:    {"/bin/codex", "login"},
		model.AgentOpenCode: {"/bin/opencode", "auth", "login"},
		model.AgentGrok:     {"/bin/grok", "login"},
		model.AgentAgy:      {"/bin/agy"},
	}
	for id, w := range want {
		if got := s.LoginArgv(id); !reflect.DeepEqual(got, w) {
			t.Errorf("%s: %q, want %q", id, got, w)
		}
	}
	if s.LoginArgv("zzz") != nil {
		t.Error("unknown agent should give nil")
	}
}

// ---------------------------------------------------------------- detection

func TestLoginParsers(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"claude yes", parseClaudeLogin(Result{Stdout: `{"loggedIn":true,"loginExpiresAt":"2026-12-19T09:24:37.465Z"}`}, now), LoginYes},
		{"claude expiring", parseClaudeLogin(Result{Stdout: `{"loggedIn":true,"loginExpiresAt":"2026-12-03T09:24:37Z"}`}, now), LoginExpiring},
		{"claude no", parseClaudeLogin(Result{Stdout: `{"loggedIn":false}`, ExitCode: 1}, now), LoginNo},
		{"claude junk", parseClaudeLogin(Result{Stdout: "boom"}, now), LoginUnknown},
		{"codex yes", parseCodexLogin(Result{Stdout: "Logged in using ChatGPT"}), LoginYes},
		{"codex no", parseCodexLogin(Result{Stdout: "Not logged in", ExitCode: 1}), LoginNo},
		{"codex unknown", parseCodexLogin(Result{Stderr: "weird", ExitCode: 2}), LoginUnknown},
		{"opencode yes", parseOpenCodeLogin(Result{Stdout: `[{"id":"openai","connections":[{"type":"credential"}]}]`}), LoginYes},
		{"opencode no", parseOpenCodeLogin(Result{Stdout: `[]`}), LoginNo},
		{"opencode unknown", parseOpenCodeLogin(Result{Stdout: "x"}), LoginUnknown},
		{"grok no", parseGrokLogin(Result{Stdout: "You are not authenticated.\n\nAvailable models:\n  - a"}), LoginNo},
		{"grok yes", parseGrokLogin(Result{Stdout: "Default model: a\n\nAvailable models:\n  - a"}), LoginYes},
		{"agy unknown", parseAgyLogin(Result{Stdout: "Fetching available models..."}), LoginUnknown},
		{"agy no", parseAgyLogin(Result{Stderr: "Error: not authenticated"}), LoginNo},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: got %s want %s", c.name, c.got, c.want)
		}
	}
}

func TestModelParsers(t *testing.T) {
	if got := parseCodexModels(`{"models":[{"slug":"a","visibility":"list"},{"slug":"hidden","visibility":"hide"},{"slug":"b"}]}`); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("codex %v", got)
	}
	if got := parseLineModels("openai/gpt-5\nnoise line\nanthropic/claude\n"); !reflect.DeepEqual(got, []string{"openai/gpt-5", "anthropic/claude"}) {
		t.Errorf("opencode %v", got)
	}
	if got := parseGrokModels("You are not authenticated.\n\nDefault model: grok-4.6\n\nAvailable models:\n  - grok-4.7\n  * grok-4.6 (default)\n"); !reflect.DeepEqual(got, []string{"grok-4.7", "grok-4.6"}) {
		t.Errorf("grok %v", got)
	}
	if got := parseAgyModels("Fetching available models...\ngemini-4-neon-high\tGemini 4 Neon (High)\nx\tY\n"); !reflect.DeepEqual(got, []string{"gemini-4-neon-high", "x"}) {
		t.Errorf("agy %v", got)
	}
	if parseVersion("2.1.334 (Claude Code)") != "2.1.334" || parseVersion("codex-cli 0.154.0\n") != "0.154.0" || parseVersion("grok 1.0.59 (908a62f6d922) [alpha]") != "1.0.59" {
		t.Error("parseVersion")
	}
}

func TestListAndCache(t *testing.T) {
	var calls atomic.Int32
	run := func(ctx context.Context, c Cmd) (Result, error) {
		calls.Add(1)
		cmd := strings.TrimPrefix(strings.ReplaceAll(c.Name, "\\", "/"), "/bin/") + " " + strings.Join(c.Args, " ")
		switch cmd {
		case "claude --version":
			return Result{Stdout: "2.1.334 (Claude Code)"}, nil
		case "claude auth status --json":
			return Result{Stdout: `{"loggedIn":true,"loginExpiresAt":"2099-01-01T00:00:00Z"}`}, nil
		case "codex --version":
			return Result{Stdout: "codex-cli 0.154.0"}, nil
		case "codex login status":
			return Result{Stdout: "Not logged in", ExitCode: 1}, nil
		case "codex debug models":
			return Result{Stdout: `{"models":[{"slug":"gpt-z"}]}`}, nil
		}
		return Result{ExitCode: 1}, nil
	}
	t.Setenv("CCE_HOME", t.TempDir())
	now := time.Now()
	s := New(Options{UserHome: t.TempDir(),
		Run: run, Now: func() time.Time { return now },
		LookPath: func(f string) (string, error) {
			if f == "grok" || f == "agy" {
				return "", os.ErrNotExist
			}
			return "/bin/" + f, nil
		},
	})
	list, err := s.List(context.Background())
	if err != nil || len(list) != 5 {
		t.Fatalf("%v %v", list, err)
	}
	by := map[model.AgentID]extapi.AgentInfo{}
	for _, i := range list {
		by[i.ID] = i
	}
	if c := by[model.AgentClaude]; !c.Installed || c.Version != "2.1.334" || c.LoggedIn != LoginYes || len(c.Models) == 0 {
		t.Errorf("claude %+v", c)
	}
	if c := by[model.AgentCodex]; c.LoggedIn != LoginNo || !reflect.DeepEqual(c.Models, []string{"gpt-z"}) {
		t.Errorf("codex %+v", c)
	}
	if o := by[model.AgentOpenCode]; !o.Installed || o.LoggedIn != LoginUnknown || len(o.Models) == 0 { // failing probes degrade
		t.Errorf("opencode %+v", o)
	}
	if g := by[model.AgentGrok]; g.Installed || g.LoggedIn != LoginNo {
		t.Errorf("grok %+v", g)
	}
	n := calls.Load()
	if _, err := s.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != n {
		t.Errorf("second List should be served from cache (%d -> %d calls)", n, calls.Load())
	}
	now = now.Add(time.Hour)
	_, _ = s.List(context.Background())
	if calls.Load() == n {
		t.Error("cache should expire")
	}
	if _, err := s.Models(context.Background(), "zzz"); err == nil {
		t.Error("unknown agent")
	}
}

func TestLiveList(t *testing.T) {
	if os.Getenv("CCE_LIVE") != "1" {
		t.Skip("set CCE_LIVE=1")
	}
	t.Setenv("CCE_HOME", t.TempDir())
	list, err := New(Options{}).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range list {
		t.Logf("%s installed=%v v=%s login=%s models=%d", i.ID, i.Installed, i.Version, i.LoggedIn, len(i.Models))
	}
}
