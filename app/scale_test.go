package app

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestStepScale(t *testing.T) {
	cases := []struct{ cur, dir, want int }{
		{100, 1, 110}, {100, -1, 90}, {0, 1, 110}, {80, -1, 80}, {200, 1, 200},
		{150, 0, 100}, {125, -1, 110}, {137, 1, 150}, {999, 1, 110},
	}
	for _, c := range cases {
		if got := stepScale(c.cur, c.dir); got != c.want {
			t.Errorf("stepScale(%d,%d)=%d want %d", c.cur, c.dir, got, c.want)
		}
	}
}

func TestPctLabels(t *testing.T) {
	for _, s := range scaleSteps {
		if parsePct(pctLabel(s)) != s {
			t.Errorf("round trip %d", s)
		}
	}
	if parsePct("nope") != 100 {
		t.Error("unknown label resets to 100")
	}
}

func TestZoomChord(t *testing.T) {
	cases := []struct {
		mods ui.Modifiers
		key  ui.Key
		dir  int
		ok   bool
	}{
		{ui.Ctrl, ui.KeyEqual, 1, true},
		{ui.Ctrl | ui.Shift, ui.KeyEqual, 1, true}, // "+" on a US layout
		{ui.Ctrl, ui.KeyMinus, -1, true},
		{ui.Ctrl, ui.Key0, 0, true},
		{ui.Ctrl | ui.Alt, ui.KeyEqual, 1, true},
		{ui.Ctrl | ui.Shift, ui.Key0, 0, false},
		{0, ui.KeyEqual, 0, false},
		{ui.Alt, ui.KeyMinus, 0, false},
		{ui.Ctrl, ui.KeyT, 0, false},
	}
	for _, c := range cases {
		dir, ok := zoomChord(c.mods, c.key)
		if ok != c.ok || (ok && dir != c.dir) {
			t.Errorf("zoomChord(%v,%v)=%d,%v want %d,%v", c.mods, c.key, dir, ok, c.dir, c.ok)
		}
	}
}
