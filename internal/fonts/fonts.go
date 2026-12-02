// Package fonts embeds Maple Mono (https://github.com/subframe7536/maple-font,
// v7.9, SIL Open Font License 1.1 — see maple/LICENSE.txt) as cc-engine's
// built-in monospace font: the Nerd Font build for the native terminal (agent
// TUIs use NF icons) and woff2 files for the WebViews (app/web/fonts).
//
// CJK: the embedded build has no CJK glyphs; Chinese falls back to the system
// font. The "CN" build (~150 MB) is not embedded; see DownloadCN (TODO).
package fonts

import (
	"embed"
	"sync"
)

// Family is the name the native UI and the terminal use.
const Family = "Maple Mono NF"

// TerminalFamily is the terminal's family list: Maple Mono first, then the
// system's monospace font (and its CJK fallback).
const TerminalFamily = Family + ", Cascadia Mono, monospace"

//go:embed maple/*.ttf
var files embed.FS

var (
	once sync.Once
	err  error
)

// Register registers every embedded face under Family with the given
// register func (ui.RegisterFont). Safe to call more than once.
func Register(register func(data []byte, family string) error) error {
	once.Do(func() {
		for _, n := range []string{"Regular", "Bold", "Italic", "BoldItalic"} {
			b, e := files.ReadFile("maple/MapleMono-NF-" + n + ".ttf")
			if e == nil {
				e = register(b, Family)
			}
			if e != nil {
				err = e
				return
			}
		}
	})
	return err
}
