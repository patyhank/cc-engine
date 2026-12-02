// Package app is the GUI: MyGo native UI with title-bar tabs (one per
// session, Windows Terminal style), the output pane (top), the native PTY
// terminal (bottom, libghostty via plugins/terminal), the right panel
// (artifacts / tasks / extension views, a WebView) and the status bar.
//
// OWNER: agent "app". See docs/PLAN.md §1.8 and the design canvas.
package app

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/patyhank/cc-engine/internal/agents"
	"github.com/patyhank/cc-engine/internal/fonts"
	"github.com/patyhank/cc-engine/internal/ipc"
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
	name := "cc-engine"
	if h := os.Getenv("CCE_HOME"); h != "" { // a CCE_HOME run (tests, live checks) is its own instance
		sum := sha1.Sum([]byte(strings.ToLower(h)))
		name += "-" + hex.EncodeToString(sum[:4])
	}
	mygo.App.SetName(name)
	if err := fonts.Register(ui.RegisterFont); err != nil {
		log.Printf("cc-engine: fonts: %v", err)
	}
	if err := fonts.RegisterCN(ui.RegisterFont); err != nil { // optional download, if installed
		log.Printf("cc-engine: fonts (CN): %v", err)
	}
	if !mygo.App.RequestSingleInstanceLock() {
		return nil // the first instance was asked to focus itself
	}
	// agy exception to zero-footprint: undo an agy MCP overlay a crashed run left behind.
	if w, err := agents.RecoverAgy(); err != nil {
		log.Printf("cc-engine: agy recover: %v", err)
	} else if w != "" {
		log.Printf("cc-engine: agy recover: %s", w)
	}
	var g *gui // set once the services exist; terminals only start after that
	svc, err := WireReal(d, newPTYFactory(func(m ui.Modifiers, k ui.Key) bool { return g != nil && g.hotkey(m, k) }))
	if err != nil {
		return err
	}
	g = newGUI(svc)
	b := NewBindings(svc)
	g.bind = b
	b.FocusSession = func(id model.ID) { g.post(func() { g.activate(id); g.focusWindow() }) }
	b.OpenArtifact = func(id model.ID) { g.post(func() { g.openArtifact(id) }) }
	b.CardsSize = func(id model.ID, w, h int) { g.post(func() { g.setCardsSize(id, w, h) }) }
	b.Zoom = func(dir int) { g.post(func() { g.adjustScale(scaleUI, dir) }) }
	mygo.BindAs("cce", b)
	mygo.SetFrontend(newFrontend(svc.Extensions))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer svc.Close()
	svc.Sessions.Watch(ctx)
	svc.Start(ctx)
	StartUsage(ctx, svc)
	forwardEvents(ctx, svc.Bus, broadcastEvent)
	replayInbox(svc.Bus)
	serveIPC(ctx, svc)

	mygo.App.OnSecondInstance(func([]string, string) { g.post(g.focusWindow) })
	mygo.App.WhenReady(g.createWindow)
	err = mygo.App.Run()
	svc.Sessions.CloseAll()
	return err
}

// serveIPC starts the relay endpoint (named pipe) in the background. Hooks
// and MCP calls of the agents' relays arrive through it.
func serveIPC(ctx context.Context, svc *Services) {
	go func() {
		err := ipc.Serve(ctx, NewHandler(svc))
		if err != nil && !errors.Is(err, ipc.ErrAlreadyRunning) {
			log.Printf("cc-engine: ipc: %v", err)
		}
	}()
}

// replayInbox publishes the hook events the relays stored in paths.Inbox()
// while the GUI was not running, then empties the file.
func replayInbox(b interface{ Publish(model.Event) }) {
	p := paths.Inbox()
	f, err := os.Open(p)
	if err != nil {
		return
	}
	var evs []model.Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 64<<20)
	for sc.Scan() {
		var ev model.Event
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Kind != "" {
			evs = append(evs, ev)
		}
	}
	_ = f.Close()
	if err := os.Truncate(p, 0); err != nil {
		log.Printf("cc-engine: truncate inbox: %v", err)
	}
	for _, ev := range evs {
		b.Publish(ev)
	}
}
