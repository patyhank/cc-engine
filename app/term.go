package app

import (
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/patyhank/cc-engine/internal/fonts"
	"github.com/patyhank/cc-engine/internal/paths"
)

// wtTheme is the terminal palette of the Windows Terminal "efficiency" style
// (docs/AGENTS.md "Style").
func wtTheme() *terminal.Theme {
	t := terminal.DarkTheme()
	t.Foreground = ui.Hex("#CCCCCC")
	t.Background = ui.Hex("#0C0C0C")
	t.Selection = ui.Hex("#FFFFFF").Alpha(0.3)
	t.Palette = [16]ui.Color{
		ui.Hex("#0C0C0C"), ui.Hex("#C50F1F"), ui.Hex("#13A10E"), ui.Hex("#C19C00"),
		ui.Hex("#0037DA"), ui.Hex("#881798"), ui.Hex("#3A96DD"), ui.Hex("#CCCCCC"),
		ui.Hex("#767676"), ui.Hex("#E74856"), ui.Hex("#16C60C"), ui.Hex("#F9F1A5"),
		ui.Hex("#3B78FF"), ui.Hex("#B4009E"), ui.Hex("#61D6D6"), ui.Hex("#F2F2F2"),
	}
	return t
}

// newPTYFactory returns the real termFactory over plugins/terminal. hotkey
// sees keys first (Ctrl+Shift+P etc.) so GUI shortcuts work with the terminal
// focused.
func newPTYFactory(hotkey func(mods ui.Modifiers, key ui.Key) bool) termFactory {
	return func(spec termSpec) (ptyConn, error) {
		var term *terminal.Terminal
		t, err := terminal.New(terminal.Options{
			Command:       spec.Command,
			Dir:           spec.Dir,
			Env:           spec.Env,
			Theme:         wtTheme(),
			DarkTheme:     wtTheme(),
			Font:          terminal.Font{Family: fonts.TerminalFamilyList(), Size: termFontSize},
			NoExitMessage: false,
			OnTitle:       spec.OnTitle,
			OnExit:        spec.OnExit,
			OnKey:         hotkey,
			OnPaste: func(d transfer.Data) bool {
				return handleImagePaste(d, spec.Agent, func() string { return paths.Attachments(string(spec.Session)) }, term, time.Now)
			},
		})
		if err != nil {
			return nil, err
		}
		term = t
		return t, nil
	}
}
