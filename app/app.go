// Package app is the GUI: MyGo native UI with title-bar tabs (one per
// session, Windows Terminal style), the output pane (top), the native PTY
// terminal (bottom, libghostty via plugins/terminal), the right panel
// (artifacts / tasks / extension views, a WebView) and the status bar.
//
// OWNER: agent "app". See docs/PLAN.md §1.8 and the design canvas.
package app

import (
	"context"
	"fmt"
	"os"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Run opens the GUI (single instance) and blocks until it quits. Services
// that are not ready yet are replaced by in-package fallbacks (see Wire).
func Run() error { return RunWith(Deps{}) }

// RunWith is Run with explicit dependencies; nil fields use fallbacks.
func RunWith(d Deps) error {
	if err := os.MkdirAll(paths.Home(), 0o755); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	mygo.App.SetName("cc-engine")
	if !mygo.App.RequestSingleInstanceLock() {
		return nil // the first instance was asked to focus itself
	}
	var g *gui // set once the services exist; terminals only start after that
	svc, err := Wire(d, newPTYFactory(func(m ui.Modifiers, k ui.Key) bool { return g != nil && g.hotkey(m, k) }))
	if err != nil {
		return err
	}
	g = newGUI(svc)
	b := NewBindings(svc)
	b.FocusSession = func(id model.ID) { g.post(func() { g.activate(id); g.focusWindow() }) }
	mygo.BindAs("cce", b)
	mygo.SetFrontend(newFrontend())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Sessions.Watch(ctx)
	forwardEvents(ctx, svc.Bus, broadcastEvent)

	mygo.App.OnSecondInstance(func([]string, string) { g.post(g.focusWindow) })
	mygo.App.WhenReady(g.createWindow)
	err = mygo.App.Run()
	svc.Sessions.CloseAll()
	return err
}
