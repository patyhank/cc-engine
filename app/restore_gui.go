package app

import (
	"context"
	"strconv"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/patyhank/cc-engine/pkg/model"
)

// restoreTabs brings the tabs of the last run back (lazily: only the active
// one starts its agent now). It reports whether any tab was restored.
func (g *gui) restoreTabs() bool {
	path := sessionsPath()
	st := loadSavedState(path)
	defer g.svc.Sessions.EnablePersist(path) // after the restore: it must not overwrite what is being read
	if g.st.NoRestoreTabs {
		return false
	}
	items := planRestore(st, realRestoreEnv(func(id model.ID) bool {
		p, ok := g.svc.Projects.Get(id)
		return ok && len(p.Folders) > 0
	}))
	if len(items) == 0 {
		return false
	}
	active := items[0].Tab.ID
	for _, it := range items {
		g.svc.Sessions.AddDormant(it)
		if it.Tab.ID == st.Active {
			active = it.Tab.ID
		}
	}
	if s, ok := g.svc.Sessions.Get(active); ok {
		g.activeProject = s.Project
		g.rememberProject()
	}
	g.activate(active)
	g.wake(active)
	return true
}

// wake starts the agent of a restored tab that is still dormant.
func (g *gui) wake(id model.ID) {
	if !g.svc.Sessions.IsDormant(id) {
		return
	}
	go func() {
		err := g.svc.Sessions.Wake(context.Background(), id)
		g.post(func() {
			if err != nil {
				g.toast = "無法恢復分頁: " + err.Error()
			}
			g.invalidate()
		})
	}()
}

// wakeKeys are the keys that continue a dormant tab ("按任意鍵"): the UI has
// no any-key hook, so the usual typing keys are polled.
var wakeKeys = func() []ui.Key {
	ks := []ui.Key{ui.KeyEnter, ui.KeySpace, ui.KeyEscape, ui.KeyBackspace,
		ui.Key0, ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9,
		ui.KeyA, ui.KeyB, ui.KeyC, ui.KeyD, ui.KeyE, ui.KeyF, ui.KeyG, ui.KeyH, ui.KeyI, ui.KeyJ, ui.KeyK, ui.KeyL, ui.KeyM,
		ui.KeyN, ui.KeyO, ui.KeyP, ui.KeyQ, ui.KeyR, ui.KeyS, ui.KeyT, ui.KeyU, ui.KeyV, ui.KeyW, ui.KeyX, ui.KeyY, ui.KeyZ}
	return ks
}()

// dormantPane is the body of a restored tab that has not started yet.
func (g *gui) dormantPane(c *ui.Context, s *model.Session) {
	for _, k := range wakeKeys {
		if c.Shortcut(0, k) {
			g.wake(s.ID)
		}
	}
	ui.Column(c).Fill().Background(colTerm).AlignItems(ui.Center).Justify(ui.Center).Gap(z(10)).Children(func() {
		ui.Text(c, s.Title).TextColor(colMuted)
		ui.Text(c, "按任意鍵繼續對話").FontSize(z(16)).TextColor(colText)
		if ui.Button(c, "繼續對話").Clicked() {
			g.wake(s.ID)
		}
		ui.Text(c, "分頁已從上次關閉時恢復,Agent 會接回原本的對話。").TextColor(colDim).FontSize(z(12))
	})
}

// ---------------------------------------------------------------- close confirm

// watchClose asks before closing the window while sessions are mid-turn.
func (g *gui) watchClose() {
	g.win.OnClose(func(e *mygo.CloseEvent) {
		g.mu.Lock()
		ok := g.closeOK
		g.mu.Unlock()
		if ok {
			return
		}
		n := g.svc.Sessions.BusyCount()
		if n == 0 {
			return
		}
		e.PreventDefault()
		g.post(func() { g.closeBusy, g.closeAsk = n, true; g.invalidate() })
	})
}

func (g *gui) closeModal(c *ui.Context) {
	ui.Modal(c, &g.closeAsk, func() {
		g.dialogFrame(c, "settings", "關閉 CC Engine", 460, func() {
			ui.Text(c, closeWarning(g.closeBusy)).TextColor(colText)
		}, func() {
			if ui.Button(c, "取消").Clicked() {
				g.closeAsk = false
			}
			if ui.PrimaryButton(c, "關閉").Clicked() {
				g.mu.Lock()
				g.closeOK = true
				g.mu.Unlock()
				g.closeAsk = false
				g.win.Close()
			}
		})
	})
}

// requestCloseTab closes a tab, asking first when its agent is mid-turn.
func (g *gui) requestCloseTab(id model.ID) {
	if id == "" {
		return
	}
	if s, ok := g.svc.Sessions.Get(id); ok && s.State == model.StateWorking {
		g.tabCloseID, g.tabCloseAsk = id, true
		g.invalidate()
		return
	}
	g.closeTab(id)
}

func (g *gui) tabCloseModal(c *ui.Context) {
	ui.Modal(c, &g.tabCloseAsk, func() {
		g.dialogFrame(c, "settings", "關閉分頁", 460, func() {
			ui.Text(c, "這個 session 正在執行，關閉會中斷它。").TextColor(colText)
		}, func() {
			if ui.Button(c, "取消").Clicked() {
				g.tabCloseAsk = false
			}
			if ui.PrimaryButton(c, "關閉").Clicked() {
				g.tabCloseAsk = false
				g.closeTab(g.tabCloseID)
			}
		})
	})
}

func closeWarning(n int) string {
	return "有 " + strconv.Itoa(n) + " 個 session 正在執行,關閉會中斷它們(重開後會接回對話,但進行中的回合會停止)"
}
