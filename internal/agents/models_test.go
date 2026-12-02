package agents

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResolveClaudeModel(t *testing.T) {
	cases := []struct{ in, label, detail string }{
		{"opus", "Claude Opus 5.5", "claude-opus-5-5"},
		{"fable", "Claude Fable 5.2", "claude-fable-5-2"},
		{"opus[1m]", "Claude Opus 5.5 (1M)", "claude-opus-5-5[1m]"},
		{"claude-opus-4-1-20250805", "Claude Opus 4.1", "claude-opus-4-1-20250805"},
		{"opusplan", "opusplan", ""},
	}
	for _, c := range cases {
		m := ResolveClaudeModel(c.in)
		if m.ID != c.in || m.Label != c.label || m.Detail != c.detail {
			t.Errorf("%s: got %+v", c.in, m)
		}
	}
}

func defaultOf(l []ModelInfo) *ModelInfo {
	for i := range l {
		if l[i].Default {
			return &l[i]
		}
	}
	return nil
}

func TestClaudeDefaultFromSettings(t *testing.T) {
	home, proj := t.TempDir(), t.TempDir()
	if d := defaultOf(claudeModelList(home, proj)); d != nil {
		t.Fatalf("no settings model must mark no default: %+v", d)
	}
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"opus"}`)
	if d := defaultOf(claudeModelList(home, proj)); d == nil || d.ID != "opus" || d.Detail != "claude-opus-5-5" {
		t.Fatalf("user default: %+v", d)
	}
	writeFile(t, filepath.Join(proj, ".claude", "settings.json"), `{"model":"opus[1m]"}`)
	l := claudeModelList(home, proj)
	d := defaultOf(l)
	if d == nil || d.ID != "opus[1m]" || d.Detail != "claude-opus-5-5[1m]" || len(l) != 5 {
		t.Fatalf("project default / extra id: %+v (%d)", d, len(l))
	}
	n := 0
	for _, m := range l {
		if m.Default {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d defaults", n)
	}
}

func TestCodexDefaultFromConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", "")
	writeFile(t, filepath.Join(home, ".codex", "config.toml"), "model_reasoning_effort = \"high\"\nmodel = \"gpt-b\"\n[projects.x]\nmodel = \"nope\"\n")
	if got := codexConfigModel(home); got != "gpt-b" {
		t.Fatalf("got %q", got)
	}
}

func TestParseModelInfos(t *testing.T) {
	cx := parseCodexModelInfos(`{"models":[{"slug":"a","display_name":"GPT A","visibility":"list"},{"slug":"h","visibility":"hide"},{"slug":"b"}]}`)
	if len(cx) != 2 || cx[0].Label != "GPT A" || cx[0].Detail != "a" || cx[1].Label != "b" {
		t.Fatalf("codex: %+v", cx)
	}
	oc := parseLineModelInfos("openai/gpt-5\nnoise line\n")
	if len(oc) != 1 || oc[0].ID != "openai/gpt-5" || oc[0].Label != "gpt-5 · openai" {
		t.Fatalf("opencode: %+v", oc)
	}
	gk := parseGrokModelInfos("Default model: grok-4.7\n\nAvailable models:\n  * grok-4.7 (default)\n  - grok-4.6\n")
	if len(gk) != 2 || !gk[0].Default || gk[1].Default || gk[1].ID != "grok-4.6" {
		t.Fatalf("grok: %+v", gk)
	}
	ag := parseAgyModelInfos("Fetching available models...\ngemini-x\tGemini X (High)\n")
	if len(ag) != 1 || ag[0].ID != "gemini-x" || ag[0].Label != "Gemini X (High)" {
		t.Fatalf("agy: %+v", ag)
	}
}
