package app

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/patyhank/cc-engine/internal/exthost"
)

// extKey is one extension command bound to a chord.
type extKey struct {
	mods ui.Modifiers
	key  ui.Key
	cmd  string
}

// parseChord reads "Ctrl+Shift+K" (modifiers Ctrl, Shift, Alt; key a letter or digit).
func parseChord(s string) (ui.Modifiers, ui.Key, bool) {
	var mods ui.Modifiers
	var key ui.Key
	found := false
	for _, p := range strings.Split(s, "+") {
		switch strings.ToLower(strings.TrimSpace(p)) {
		case "ctrl", "control":
			mods |= ui.Ctrl
		case "shift":
			mods |= ui.Shift
		case "alt":
			mods |= ui.Alt
		case "":
			return 0, 0, false
		default:
			k, ok := letterKeys[strings.ToUpper(strings.TrimSpace(p))]
			if !ok || found {
				return 0, 0, false
			}
			key, found = k, true
		}
	}
	return mods, key, found && mods != 0
}

var letterKeys = map[string]ui.Key{
	"A": ui.KeyA, "B": ui.KeyB, "C": ui.KeyC, "D": ui.KeyD, "E": ui.KeyE, "F": ui.KeyF, "G": ui.KeyG,
	"H": ui.KeyH, "I": ui.KeyI, "J": ui.KeyJ, "K": ui.KeyK, "L": ui.KeyL, "M": ui.KeyM, "N": ui.KeyN,
	"O": ui.KeyO, "P": ui.KeyP, "Q": ui.KeyQ, "R": ui.KeyR, "S": ui.KeyS, "T": ui.KeyT, "U": ui.KeyU,
	"V": ui.KeyV, "W": ui.KeyW, "X": ui.KeyX, "Y": ui.KeyY, "Z": ui.KeyZ, "0": ui.Key0,
}

// appChord reports whether the app itself uses the chord.
func appChord(mods ui.Modifiers, key ui.Key) bool {
	if _, ok := zoomChord(mods, key); ok {
		return true
	}
	switch {
	case mods == ui.Ctrl|ui.Shift && (key == ui.KeyP || key == ui.KeyUp || key == ui.KeyT || key == ui.KeyTab),
		mods == ui.Ctrl && key == ui.KeyTab:
		return true
	}
	return false
}

// buildExtKeys binds the commands that declare a keybinding; unparsable chords,
// chords the app uses, and later duplicates are skipped.
func buildExtKeys(cmds []exthost.CommandInfo) []extKey {
	var out []extKey
	for _, c := range cmds {
		if c.Keybinding == "" {
			continue
		}
		mods, key, ok := parseChord(c.Keybinding)
		if !ok || appChord(mods, key) {
			continue
		}
		dup := false
		for _, k := range out {
			dup = dup || (k.mods == mods && k.key == key)
		}
		if !dup {
			out = append(out, extKey{mods, key, c.ID})
		}
	}
	return out
}

func (g *gui) loadExtKeys() {
	if g.svc.Extensions == nil {
		return
	}
	keys := buildExtKeys(g.svc.Extensions.Commands())
	g.mu.Lock()
	g.extKeys = keys
	g.mu.Unlock()
}

func (g *gui) extKeyFor(mods ui.Modifiers, key ui.Key) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, k := range g.extKeys {
		if k.mods == mods && k.key == key {
			return k.cmd, true
		}
	}
	return "", false
}
