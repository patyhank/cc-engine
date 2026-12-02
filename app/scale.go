package app

import (
	"fmt"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"
	"github.com/patyhank/cc-engine/internal/fonts"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Text and UI scaling. Three independent percentages (80%-200%) are kept in
// ~/.cce/ui.json: the whole UI (native widgets and every WebView), the
// terminal font, and the text of the output pane. Windows display scaling
// (DPI) applies on top of all of them.

var scaleSteps = []int{80, 90, 100, 110, 125, 150, 175, 200}

// uiZoom is the current UI factor; z scales a size in DIPs by it.
var uiZoom float32 = 1

func z(v float32) float32 { return v * uiZoom }

func pctOrDefault(p int) int {
	if p < scaleSteps[0] || p > scaleSteps[len(scaleSteps)-1] {
		return 100
	}
	return p
}

// stepScale moves dir (+1/-1) steps from cur along scaleSteps, clamped; dir 0
// resets to 100.
func stepScale(cur, dir int) int {
	if dir == 0 {
		return 100
	}
	cur = pctOrDefault(cur)
	idx := 0
	for i, s := range scaleSteps {
		if s <= cur {
			idx = i
		}
	}
	idx += dir
	if idx < 0 {
		idx = 0
	}
	if idx >= len(scaleSteps) {
		idx = len(scaleSteps) - 1
	}
	return scaleSteps[idx]
}

func pctLabel(p int) string { return fmt.Sprintf("%d%%", pctOrDefault(p)) }

func pctLabels() []string {
	var out []string
	for _, s := range scaleSteps {
		out = append(out, pctLabel(s))
	}
	return out
}

func parsePct(l string) int {
	for _, s := range scaleSteps {
		if pctLabel(s) == l {
			return s
		}
	}
	return 100
}

type scaleKind int

const (
	scaleUI scaleKind = iota
	scaleTerm
	scaleOut
)

func (s *uiState) pct(k scaleKind) *int {
	switch k {
	case scaleTerm:
		return &s.TermScale
	case scaleOut:
		return &s.OutScale
	}
	return &s.UIScale
}

var scaleNames = map[scaleKind]string{scaleUI: "介面", scaleTerm: "終端機字級", scaleOut: "輸出文字"}

// adjustScale steps one scale (dir 0 resets), persists it, applies it and
// shows the new value.
func (g *gui) adjustScale(k scaleKind, dir int) {
	p := g.st.pct(k)
	*p = stepScale(*p, dir)
	g.st.save()
	g.applyScale()
	g.toast = scaleNames[k] + " " + pctLabel(*p)
	g.invalidate()
}

// applyScale pushes the saved scales to the native theme factor, the
// WebViews' zoom and every terminal.
func (g *gui) applyScale() {
	uiZoom = float32(pctOrDefault(g.st.UIScale)) / 100
	for id, v := range g.outViews {
		if v != nil {
			g.zoomView(v, id)
		}
	}
	for id, v := range g.cardViews {
		if v != nil {
			g.zoomView(v, id)
		}
	}
	if g.panel != nil {
		g.panel.Page().SetZoomFactor(float64(uiZoom))
	}
	g.applyTermFont()
}

// zoomView sets a WebView's zoom: UI scale, times the output text scale for
// the output pane.
func (g *gui) zoomView(v *mygo.WebView, _ model.ID) {
	v.Page().SetZoomFactor(float64(uiZoom) * float64(pctOrDefault(g.st.OutScale)) / 100)
}

func termFont(st uiState) terminal.Font {
	// Effective size: base x the terminal scale x the global UI scale.
	return terminal.Font{Family: fonts.TerminalFamilyList(),
		Size: termFontSize * float32(pctOrDefault(st.TermScale)) / 100 * float32(pctOrDefault(st.UIScale)) / 100}
}

// themeScaled returns the theme with its font size and spacing scaled.
func themeScaled(th ui.Theme) ui.Theme {
	if th.FontSize <= 0 {
		th.FontSize = 14
	}
	th.FontSize *= uiZoom
	sp := th.Spacing
	if sp <= 0 {
		sp = 4
	}
	th.Spacing = sp * uiZoom
	return th
}

// zoomChord matches the global zoom keys: Ctrl with = / + (Shift is how a US
// layout types "+"), - and 0, also with Alt (Ctrl+Alt works where a layout
// uses Ctrl+Alt for AltGr). dir is +1, -1, or 0 for reset.
func zoomChord(mods ui.Modifiers, key ui.Key) (dir int, ok bool) {
	base := mods &^ ui.Shift
	if base != ui.Ctrl && base != ui.Ctrl|ui.Alt {
		return 0, false
	}
	switch key {
	case ui.KeyEqual:
		return 1, true
	case ui.KeyMinus:
		return -1, true
	case ui.Key0:
		if mods&ui.Shift == 0 {
			return 0, true
		}
	}
	return 0, false
}

func scaleItems() []command.Item {
	return []command.Item{
		{ID: "scale.ui.in", Title: "放大介面", Keywords: "zoom scale ui", Shortcut: command.Shortcut{Mods: ui.Ctrl, Key: ui.KeyEqual}},
		{ID: "scale.ui.out", Title: "縮小介面", Keywords: "zoom scale ui", Shortcut: command.Shortcut{Mods: ui.Ctrl, Key: ui.KeyMinus}},
		{ID: "scale.ui.reset", Title: "重設縮放", Keywords: "zoom scale reset", Shortcut: command.Shortcut{Mods: ui.Ctrl, Key: ui.Key0}},
		{ID: "scale.term.in", Title: "終端機字級: 放大", Keywords: "font terminal"},
		{ID: "scale.term.out", Title: "終端機字級: 縮小", Keywords: "font terminal"},
		{ID: "scale.term.reset", Title: "終端機字級: 重設", Keywords: "font terminal"},
		{ID: "scale.out.in", Title: "輸出文字: 放大", Keywords: "font output markdown"},
		{ID: "scale.out.out", Title: "輸出文字: 縮小", Keywords: "font output markdown"},
		{ID: "scale.out.reset", Title: "輸出文字: 重設", Keywords: "font output markdown"},
	}
}

// runScaleCommand handles a scale.* palette command; false if id is not one.
func (g *gui) runScaleCommand(id string) bool {
	kinds := map[string]scaleKind{"ui": scaleUI, "term": scaleTerm, "out": scaleOut}
	var kind, act string
	if n, _ := fmt.Sscanf(id, "scale.%s", &kind); n == 0 {
		return false
	}
	for k := range kinds {
		for _, a := range []string{"in", "out", "reset"} {
			if id == "scale."+k+"."+a {
				kind, act = k, a
			}
		}
	}
	if act == "" {
		return false
	}
	dir := map[string]int{"in": 1, "out": -1, "reset": 0}[act]
	g.adjustScale(kinds[kind], dir)
	return true
}
