package app

import (
	"testing"

	"github.com/patyhank/cc-engine/internal/agents"
	"github.com/patyhank/cc-engine/pkg/model"
)

func TestTitlePriority(t *testing.T) {
	m := &Manager{entries: map[model.ID]*entry{"a": {sess: model.Session{Title: "Claude Code"}, titlePri: titleFallback}}}
	m.setTitle("a", "修正登入", titlePrompt)
	if got := m.entries["a"].sess.Title; got != "修正登入" {
		t.Fatalf("prompt: %q", got)
	}
	m.setTitle("a", "另一個提示", titlePrompt) // only the first prompt counts
	m.setTitle("a", "Fix login bug", titleOSC)
	m.setTitle("a", "第三個提示", titlePrompt)
	if got := m.entries["a"].sess.Title; got != "Fix login bug" {
		t.Fatalf("osc: %q", got)
	}
	m.setTitle("a", "task title", titleExplicit)
	m.setTitle("a", "later osc", titleOSC)
	if got := m.entries["a"].sess.Title; got != "task title" {
		t.Fatalf("explicit: %q", got)
	}
}

func TestCleanOSCTitle(t *testing.T) {
	cases := map[string]string{
		"✳ Fix login bug":                "Fix login bug",
		"⠂ Claude Code":                  "",
		"Claude Code":                    "",
		"C:\\Windows\\system32\\cmd.exe": "",
		"":                               "",
	}
	for in, want := range cases {
		if got := cleanOSCTitle(in, model.AgentClaude); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestPromptTitle(t *testing.T) {
	if got := promptTitle("  /clear "); got != "" {
		t.Fatal(got)
	}
	if got := promptTitle("a\n b   c"); got != "a b c" {
		t.Fatal(got)
	}
	if got := []rune(ellipsize("一二三四五六七八九十", 5)); len(got) != 5 || got[4] != '…' {
		t.Fatal(string(got))
	}
}

func TestStatuslineModel(t *testing.T) {
	for in, want := range map[string]string{
		`{"model":{"id":"claude-opus-5-5","display_name":"Opus 5.5"}}`: "Claude Opus 5.5",
		`{"model":{"id":"x-model","display_name":"Foo"}}`:              "Foo",
		`{"model":"claude-sonnet-5-5"}`:                                "Claude Sonnet 5.5",
		`{}`:                                                           "",
	} {
		if got := statuslineModel([]byte(in)); got != want {
			t.Errorf("%s -> %q, want %q", in, got, want)
		}
	}
}

func TestBuildChoicesDefaultLabel(t *testing.T) {
	if got := buildChoices(nil, "", "")[0].Label; got != "預設" {
		t.Fatalf("unknown default must not be guessed: %q", got)
	}
	l := []agents.ModelInfo{{ID: "sonnet", Label: "Claude Sonnet 5.5", Default: true}}
	if got := buildChoices(l, "", "")[0].Label; got != "預設（Claude Sonnet 5.5）" {
		t.Fatal(got)
	}
	if got := buildChoices(l, "", "Claude Opus 5.5")[0].Label; got != "預設（Claude Opus 5.5）" {
		t.Fatalf("live model wins: %q", got)
	}
}
