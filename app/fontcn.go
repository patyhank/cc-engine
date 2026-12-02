package app

import (
	"context"
	"fmt"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"
	"github.com/patyhank/cc-engine/internal/fonts"
	"github.com/patyhank/cc-engine/pkg/model"
)

const termFontSize = 13

// Palette command ids of the optional Chinese font.
const (
	cmdFontCNGet    = "font.cn.download"
	cmdFontCNRemove = "font.cn.remove"
)

// fontSetter is the part of the real terminal that changes its font.
type fontSetter interface{ SetFont(terminal.Font) }

// EachTerminal calls fn with the PTY of every open session.
func (m *Manager) EachTerminal(fn func(id model.ID, t ptyConn)) {
	type pair struct {
		id model.ID
		t  ptyConn
	}
	m.mu.Lock()
	var ps []pair
	for _, id := range m.order {
		if e := m.entries[id]; e != nil && e.term != nil {
			ps = append(ps, pair{id, e.term})
		}
	}
	m.mu.Unlock()
	for _, p := range ps {
		fn(p.id, p.t)
	}
}

// applyTermFont switches every open terminal to the current family list.
func (g *gui) applyTermFont() {
	f := terminal.Font{Family: fonts.TerminalFamilyList(), Size: termFontSize}
	g.svc.Sessions.EachTerminal(func(_ model.ID, t ptyConn) {
		if fs, ok := t.(fontSetter); ok {
			fs.SetFont(f)
		}
	})
}

// fontItems are the palette commands for the optional Chinese font.
func (g *gui) fontItems() []command.Item {
	if fonts.InstalledCN() {
		return []command.Item{{ID: cmdFontCNRemove, Title: "移除中文字型", Detail: "Maple Mono NF CN", Keywords: "font chinese cjk"}}
	}
	return []command.Item{{ID: cmdFontCNGet, Title: "下載中文字型（Maple Mono NF CN，約 150 MB）", Keywords: "font chinese cjk", Disabled: g.fontBusy}}
}

// downloadCNFont runs in the background; progress shows in the status bar.
func (g *gui) downloadCNFont() {
	if g.fontBusy {
		return
	}
	g.fontBusy, g.fontStatus = true, "中文字型: 準備下載…"
	go func() {
		last := -1
		err := fonts.DownloadCN(context.Background(), func(done, total int64) {
			pct := -1
			if total > 0 {
				pct = int(done * 100 / total)
			}
			if pct == last {
				return
			}
			last = pct
			g.post(func() {
				if pct >= 0 {
					g.fontStatus = fmt.Sprintf("中文字型: 下載中 %d%% (%d / %d MB)", pct, done>>20, total>>20)
				} else {
					g.fontStatus = fmt.Sprintf("中文字型: 下載中 %d MB", done>>20)
				}
			})
		})
		if err == nil {
			err = fonts.RegisterCN(ui.RegisterFont)
		}
		g.post(func() {
			g.fontBusy, g.fontStatus = false, ""
			if err != nil {
				g.toast = "中文字型下載失敗: " + err.Error()
				return
			}
			g.applyTermFont()
			g.toast = "已安裝中文字型 Maple Mono NF CN"
		})
	}()
}

func (g *gui) removeCNFont() {
	if err := fonts.RemoveCN(); err != nil {
		g.toast = "無法移除中文字型: " + err.Error()
		return
	}
	g.applyTermFont()
	g.toast = "已移除中文字型"
}
