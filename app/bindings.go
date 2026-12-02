package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/patyhank/cc-engine/internal/agents"
	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/exthost"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Bindings is the Go side of the frontend contract.
//
// MyGo binds Go methods by identifier ("Service.Method"), which cannot spell
// the contract's dotted names, so the single bound service "cce" exposes one
// entry point:
//
//	await window.mygo.call("cce.Call", "projects.list", args)
//
// Call dispatches on the contract method name (projects.list, sessions.list,
// output.list, tasks.*, artifacts.*, agents.list, attachments.save,
// ui.focusSession, ui.openArtifact, ext.views, ext.kinds, ext.call). Names
// listed by Methods().
//
// ext.call {ext, view, method, args} is how an extension's own pages reach
// the extension (exthost -> extapi.ViewHandler.HandleView).
type Bindings struct {
	s *Services
	// FocusSession is set by the GUI for ui.focusSession.
	FocusSession func(id model.ID)
	// OpenArtifact is set by the GUI for ui.openArtifact.
	OpenArtifact func(id model.ID)
	// Zoom is set by the GUI for ui.zoom {dir}: +1, -1 or 0 (reset), forwarded by
	// pages that got a zoom chord (WebViews swallow the keys).
	Zoom func(dir int)
	// CardsSize is set by the GUI for ui.cardsSize {session,width,height}: the content size (CSS px)
	// of the floating cards page over a native terminal; height 0 means nothing to show.
	CardsSize func(id model.ID, width, height int)

	once  sync.Once
	table map[string]func(ctx context.Context, raw json.RawMessage) (any, error)
}

// NewBindings creates the dispatcher over the wired services.
func NewBindings(s *Services) *Bindings { return &Bindings{s: s} }

// Call runs one frontend method.
func (b *Bindings) Call(ctx context.Context, method string, args json.RawMessage) (any, error) {
	b.once.Do(b.build)
	fn, ok := b.table[strings.TrimPrefix(method, "cce.")]
	if !ok {
		return nil, fmt.Errorf("cce: unknown method %q", method)
	}
	return fn(ctx, args)
}

// Methods lists the contract method names.
func (b *Bindings) Methods() []string {
	b.once.Do(b.build)
	out := make([]string, 0, len(b.table))
	for k := range b.table {
		out = append(out, k)
	}
	return out
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 || string(raw) == "null" {
		return v, nil
	}
	err := json.Unmarshal(raw, &v)
	return v, err
}

func (b *Bindings) build() {
	s := b.s
	t := map[string]func(ctx context.Context, raw json.RawMessage) (any, error){}
	b.table = t

	t["projects.list"] = func(context.Context, json.RawMessage) (any, error) {
		return nonNil(s.Projects.List()), nil
	}
	t["usage.get"] = b.usageGet // app/usage.go
	t["sessions.list"] = func(context.Context, json.RawMessage) (any, error) {
		return nonNil(s.Sessions.List()), nil
	}
	t["output.list"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			Session model.ID `json:"session"`
			Limit   int      `json:"limit"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return nonNil(s.Sessions.Output(a.Session, a.Limit)), nil
	}
	t["tasks.list"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			Project model.ID `json:"project"`
		}](raw)
		if err != nil {
			return nil, err
		}
		var out []model.Task
		for _, x := range s.Tasks.List() {
			if a.Project == "" || x.Project == a.Project {
				out = append(out, x)
			}
		}
		return nonNil(out), nil
	}
	t["tasks.get"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[idArgs](raw)
		if err != nil {
			return nil, err
		}
		x, ok := s.Tasks.Get(a.ID)
		if !ok {
			return nil, errors.New("task not found")
		}
		return x, nil
	}
	t["tasks.confirm"] = func(ctx context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			ID   model.ID         `json:"id"`
			Edit *extapi.Proposal `json:"edit"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return s.Tasks.Confirm(ctx, a.ID, a.Edit)
	}
	t["tasks.hold"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[idArgs](raw)
		if err != nil {
			return nil, err
		}
		if h, ok := s.Tasks.(TaskHolder); ok {
			return nil, h.Hold(a.ID)
		}
		return nil, nil
	}
	t["tasks.cancel"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[idArgs](raw)
		if err != nil {
			return nil, err
		}
		return nil, s.Tasks.Cancel(a.ID)
	}
	t["tasks.supplement"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			ID        model.ID `json:"id"`
			Text      string   `json:"text"`
			Images    []string `json:"images"`
			Interrupt bool     `json:"interrupt"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return nil, s.Tasks.Supplement(a.ID, model.Supplement{Text: a.Text, Images: a.Images, Interrupt: a.Interrupt})
	}
	t["artifacts.list"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			Project model.ID `json:"project"`
			Session model.ID `json:"session"`
		}](raw)
		if err != nil {
			return nil, err
		}
		var out []model.Artifact
		for _, x := range s.Artifacts.List(a.Session) {
			if a.Project == "" || x.Project == "" || x.Project == a.Project {
				out = append(out, x)
			}
		}
		return nonNil(out), nil
	}
	t["artifacts.get"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[idArgs](raw)
		if err != nil {
			return nil, err
		}
		x, ok := s.Artifacts.Get(a.ID)
		if !ok {
			return nil, errors.New("artifact not found")
		}
		return x, nil
	}
	t["artifacts.comment"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			ID      model.ID `json:"id"`
			Version int      `json:"version"`
			Anchor  string   `json:"anchor"`
			Text    string   `json:"text"`
			Images  []string `json:"images"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return s.Artifacts.AddComment(a.ID, model.Comment{Version: a.Version, Anchor: a.Anchor, Text: a.Text, Images: a.Images})
	}
	t["artifacts.send"] = func(ctx context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			ID     model.ID `json:"id"`
			Target struct {
				Agent   model.AgentID `json:"agent"`
				Model   string        `json:"model"`
				Session model.ID      `json:"session"`
			} `json:"target"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return b.sendArtifact(ctx, a.ID, a.Target.Agent, a.Target.Model, a.Target.Session)
	}
	registerACPBindings(b, t)
	registerMCPBindings(b, t)
	t["tasks.permission"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			ID        model.ID `json:"id"`
			RequestID model.ID `json:"requestId"`
			OptionID  string   `json:"optionId"`
		}](raw)
		if err != nil {
			return nil, err
		}
		r, ok := s.Tasks.(interface {
			Respond(id, requestID model.ID, optionID string) error
		})
		if !ok {
			return nil, errors.New("tasks: permission answers are not supported")
		}
		return nil, r.Respond(a.ID, a.RequestID, a.OptionID)
	}
	t["agents.list"] = func(ctx context.Context, _ json.RawMessage) (any, error) {
		l, err := s.Agents.List(ctx)
		return nonNil(l), err
	}
	// agents.models {agent, dir?} -> [{id,label,detail,default}]: labelled models
	// with exact ids (falls back to bare ids when the agents service has no rich list).
	t["agents.models"] = func(ctx context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			Agent model.AgentID `json:"agent"`
			Dir   string        `json:"dir"`
		}](raw)
		if err != nil {
			return nil, err
		}
		if ml, ok := s.Agents.(modelLister); ok {
			l, err := ml.ModelList(ctx, a.Agent, a.Dir)
			return nonNil(l), err
		}
		ids, err := s.Agents.Models(ctx, a.Agent)
		out := []agents.ModelInfo{}
		for _, id := range ids {
			out = append(out, agents.ModelInfo{ID: id, Label: id})
		}
		return out, err
	}
	t["attachments.save"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			DataURL string   `json:"dataURL"`
			Session model.ID `json:"session"`
		}](raw)
		if err != nil {
			return nil, err
		}
		sid := string(a.Session)
		if sid == "" {
			sid = "_web"
		}
		p, err := saveDataURL(paths.Attachments(sid), a.DataURL)
		if err != nil {
			return nil, err
		}
		return map[string]string{"path": p}, nil
	}
	t["ui.openArtifact"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[idArgs](raw)
		if err != nil {
			return nil, err
		}
		if _, ok := s.Artifacts.Get(a.ID); !ok {
			return nil, errors.New("artifact not found")
		}
		if b.OpenArtifact != nil {
			b.OpenArtifact(a.ID)
		}
		return nil, nil
	}
	t["ext.views"] = func(context.Context, json.RawMessage) (any, error) {
		if s.Extensions == nil {
			return []exthost.View{}, nil
		}
		return nonNil(s.Extensions.Views()), nil
	}
	t["ext.kinds"] = func(context.Context, json.RawMessage) (any, error) {
		if s.Extensions == nil {
			return []exthost.KindInfo{}, nil
		}
		return nonNil(s.Extensions.ArtifactKinds()), nil
	}
	t["ext.call"] = func(ctx context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			Ext    string          `json:"ext"`
			View   string          `json:"view"`
			Method string          `json:"method"`
			Args   json.RawMessage `json:"args"`
		}](raw)
		if err != nil {
			return nil, err
		}
		if s.Extensions == nil {
			return nil, errors.New("no extensions")
		}
		return s.Extensions.HandleView(ctx, a.Ext, a.View, a.Method, a.Args)
	}
	t["ui.zoom"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[struct {
			Dir int `json:"dir"`
		}](raw)
		if err != nil {
			return nil, err
		}
		if b.Zoom != nil {
			b.Zoom(a.Dir)
		}
		return map[string]bool{"ok": true}, nil
	}
	t["ui.cardsSize"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		var a struct {
			Session       model.ID `json:"session"`
			Width, Height int
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		if b.CardsSize != nil {
			b.CardsSize(a.Session, a.Width, a.Height)
		}
		return map[string]bool{"ok": true}, nil
	}
	t["ui.focusSession"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, err := decode[idArgs](raw)
		if err != nil {
			return nil, err
		}
		if _, ok := s.Sessions.Get(a.ID); !ok {
			return nil, errors.New("session not found")
		}
		if b.FocusSession != nil {
			b.FocusSession(a.ID)
		}
		return nil, nil
	}
}

type idArgs struct {
	ID model.ID `json:"id"`
}

func nonNil[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}

// artifactMessage formats the unsent comments of an artifact as the text sent
// to an agent.
func artifactMessage(a model.Artifact) (string, []model.ID, []string) {
	var sb strings.Builder
	var ids []model.ID
	var images []string
	fmt.Fprintf(&sb, "請依照以下對成品「%s」的意見修改:\n", a.Title)
	for _, c := range a.Comments {
		if c.Sent {
			continue
		}
		ids = append(ids, c.ID)
		if c.Anchor != "" {
			fmt.Fprintf(&sb, "- [%s] %s\n", c.Anchor, c.Text)
		} else {
			fmt.Fprintf(&sb, "- %s\n", c.Text)
		}
		images = append(images, c.Images...)
	}
	for _, p := range images {
		fmt.Fprintf(&sb, "附圖: %s\n", p)
	}
	return sb.String(), ids, images
}

func (b *Bindings) sendArtifact(ctx context.Context, id model.ID, agent model.AgentID, mdl string, session model.ID) (any, error) {
	s := b.s
	art, ok := s.Artifacts.Get(id)
	if !ok {
		return nil, errors.New("artifact not found")
	}
	msg, ids, images := artifactMessage(art)
	if len(ids) == 0 {
		return nil, errors.New("沒有未送出的意見")
	}
	target := session
	if target == "" {
		src, _ := s.Sessions.Get(art.Session)
		dir := src.Dir
		folder := src.Folder
		proj := art.Project
		if proj == "" {
			proj = src.Project
		}
		if dir == "" {
			if p, ok := s.Projects.Get(proj); ok && len(p.Folders) > 0 {
				dir, folder = p.Folders[0].Path, p.Folders[0].Path
			}
		}
		if agent == "" {
			agent = model.AgentClaude
		}
		ns, err := s.Sessions.Open(ctx, core.OpenRequest{
			Project: proj, Folder: folder, Dir: dir, Agent: agent, Model: mdl, Title: art.Title, Prompt: msg, Images: images,
		})
		if err != nil {
			return nil, err
		}
		target = ns.ID
	} else if err := s.Sessions.Send(target, msg, true); err != nil {
		return nil, err
	}
	if err := s.Artifacts.MarkSent(id, ids); err != nil {
		return nil, err
	}
	return map[string]any{"session": target, "comments": len(ids)}, nil
}

var (
	eventOnce sync.Once
	ccEvent   *mygo.Event[model.Event]
)

// broadcastEvent sends a bus event to every page as "cce.event".
func broadcastEvent(ev model.Event) {
	eventOnce.Do(func() { ccEvent = mygo.NewEvent[model.Event]("cce.event") })
	_ = ccEvent.Broadcast(ev)
}

// forwardEvents pipes every bus event to emit until ctx ends.
func forwardEvents(ctx context.Context, bus core.Bus, emit func(model.Event)) {
	ch, cancel := bus.Subscribe()
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				emit(ev)
			}
		}
	}()
}
