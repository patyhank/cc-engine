package app

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/patyhank/cc-engine/internal/exthost"
)

func TestParseChord(t *testing.T) {
	m, k, ok := parseChord("Ctrl+Shift+G")
	if !ok || m != ui.Ctrl|ui.Shift || k != ui.KeyG {
		t.Fatalf("got %v %v %v", m, k, ok)
	}
	for _, bad := range []string{"", "G", "Ctrl+", "Ctrl+Foo", "Ctrl+A+B"} {
		if _, _, ok := parseChord(bad); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
}

func TestBuildExtKeys(t *testing.T) {
	keys := buildExtKeys([]exthost.CommandInfo{
		{ID: "council.fromSession", Keybinding: "Ctrl+Shift+G"},
		{ID: "council.open", Keybinding: "Ctrl+Shift+K"},
		{ID: "x.clash", Keybinding: "Ctrl+Shift+T"}, // app: new tab
		{ID: "x.dup", Keybinding: "ctrl+shift+k"},
		{ID: "x.none"},
	})
	if len(keys) != 2 || keys[0].cmd != "council.fromSession" || keys[1].cmd != "council.open" {
		t.Fatalf("%+v", keys)
	}
}
