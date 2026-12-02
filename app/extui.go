package app

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/exthost"
	"github.com/patyhank/cc-engine/pkg/model"
)

// extMsg is the payload of the JS event "cce.ext": a message an extension
// posted to its own panel/tab page (UI().Post). Pages filter on Ext.
type extMsg struct {
	Ext  string          `json:"ext"`
	View string          `json:"view"`
	Msg  json.RawMessage `json:"msg"`
}

var (
	extEventOnce sync.Once
	ccExtEvent   *mygo.Event[extMsg]
)

func broadcastExt(m extMsg) {
	extEventOnce.Do(func() { ccExtEvent = mygo.NewEvent[extMsg]("cce.ext") })
	_ = ccExtEvent.Broadcast(m)
}

// uiSink implements exthost.UISink for the GUI: notifications, status items,
// output decorations, messages to extension pages and confirmations.
type uiSink struct {
	bus core.Bus
	out core.Output

	mu     sync.Mutex
	g      *gui
	status map[string]string
}

var _ exthost.UISink = (*uiSink)(nil)

func newUISink(b core.Bus, out core.Output) *uiSink {
	return &uiSink{bus: b, out: out, status: map[string]string{}}
}

// attach connects the window; before that, UI requests only reach the bus.
func (u *uiSink) attach(g *gui) {
	u.mu.Lock()
	u.g = g
	u.mu.Unlock()
}

func (u *uiSink) gui() *gui {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.g
}

// statusTexts returns the extensions' status items, ordered by key.
func (u *uiSink) statusTexts() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	keys := make([]string, 0, len(u.status))
	for k, v := range u.status {
		if strings.TrimSpace(v) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = u.status[k]
	}
	return out
}

func (u *uiSink) Notify(extID string, n model.Notification) {
	if u.bus != nil {
		raw, _ := json.Marshal(n)
		u.bus.Publish(model.Event{Kind: model.EvNotify, Source: extID, Data: raw})
	}
	if g := u.gui(); g != nil && n.Text != "" {
		g.post(func() { g.toast = n.Text })
	}
}

func (u *uiSink) SetStatus(extID, itemID, text string) {
	u.mu.Lock()
	u.status[extID+"/"+itemID] = text
	g := u.g
	u.mu.Unlock()
	if g != nil {
		g.invalidate()
	}
}

func (u *uiSink) Decorate(extID string, session model.ID, item model.OutputItem) {
	if u.out == nil {
		return
	}
	item.Session = session
	if item.ID == "" {
		item.ID = model.NewID("o")
	}
	if item.Time.IsZero() {
		item.Time = time.Now()
	}
	if item.Source == "" {
		item.Source = extID
	}
	u.out.Append(item)
}

// Post sends msg to the extension's page as the JS event "cce.ext". A map
// message with "open": true also brings the panel into view in the right
// panel (e.g. council.open).
func (u *uiSink) Post(extID, viewID string, msg any) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	broadcastExt(extMsg{Ext: extID, View: viewID, Msg: raw})
	if m, ok := msg.(map[string]any); ok && m["open"] == true {
		if g := u.gui(); g != nil {
			g.post(func() { g.revealView(viewID, false) })
		}
	}
	return nil
}

func (u *uiSink) Confirm(ctx context.Context, extID, title, body string) (bool, error) {
	g := u.gui()
	if g == nil {
		return false, errors.New("app: no window")
	}
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent: g.win, Type: mygo.MessageQuestion, Title: "cc-engine", Message: title, Detail: body,
		Buttons: []string{"確定", "取消"}, DefaultButton: 0, CancelButton: 1,
	})
	if err != nil {
		return false, err
	}
	return res.Button == 0, nil
}
