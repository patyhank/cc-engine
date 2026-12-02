// Package exthost loads extensions, implements extapi.Host on top of the core
// services, routes commands, MCP tools, hooks and panel messages.
//
// OWNER: agent "artifacts". See docs/PLAN.md §1.5.
package exthost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

var (
	// ErrPermission is matched (errors.Is) by every permission denial.
	ErrPermission     = errors.New("exthost: permission denied")
	ErrUnknownTool    = errors.New("exthost: unknown tool")
	ErrUnknownCommand = errors.New("exthost: unknown command")
	ErrUnknownExt     = errors.New("exthost: unknown extension")
	ErrDisabled       = errors.New("exthost: extension disabled")
)

// PermissionError says which extension tried what without which permission.
type PermissionError struct {
	Ext  string
	Perm extapi.Permission
	Op   string
}

func (e *PermissionError) Error() string {
	return fmt.Sprintf("exthost: %s needs permission %q for %s", e.Ext, e.Perm, e.Op)
}
func (e *PermissionError) Is(t error) bool { return t == ErrPermission }

// UISink is implemented by the GUI (app). extID attributes every call.
type UISink interface {
	Notify(extID string, n model.Notification)
	SetStatus(extID, itemID, text string)
	Decorate(extID string, session model.ID, item model.OutputItem)
	// Post delivers msg to the extension's panel/tab page viewID.
	Post(extID, viewID string, msg any) error
	Confirm(ctx context.Context, extID, title, body string) (bool, error)
}

// SettingsSource returns the extension's raw settings section, if any.
// The value may be a map[string]any (already-parsed config.toml table),
// json.RawMessage / []byte / string holding JSON or TOML text, or nil.
type SettingsSource interface {
	Section(extID string) (any, bool)
}

// Deps are the core services the host is built from. UI, Settings, Bus and
// Log may be nil.
type Deps struct {
	Projects  core.Projects
	Agents    core.Agents
	Sessions  core.Sessions
	Tasks     core.Tasks
	Artifacts core.Artifacts
	Bus       core.Bus
	UI        UISink
	Settings  SettingsSource
	Log       *slog.Logger
	// StateFile overrides paths.Home()/extensions.json (tests).
	StateFile string
}

type entry struct {
	ext     extapi.Extension
	man     extapi.Manifest
	host    *host
	enabled bool
	active  bool
	err     string
}

// Manager owns the loaded extensions. It is safe for concurrent use.
type Manager struct {
	d     Deps
	log   *slog.Logger
	state string

	mu      sync.Mutex
	order   []string
	exts    map[string]*entry
	enabled map[string]bool // persisted; absent = enabled
}

// New builds a Manager and reads the persisted enable/disable state.
func New(d Deps) *Manager {
	m := &Manager{d: d, log: d.Log, exts: map[string]*entry{}, enabled: map[string]bool{}}
	if m.log == nil {
		m.log = slog.Default()
	}
	m.state = d.StateFile
	if m.state == "" {
		m.state = filepath.Join(paths.Home(), "extensions.json")
	}
	if b, err := os.ReadFile(m.state); err == nil {
		_ = json.Unmarshal(b, &m.enabled)
	}
	return m
}

func shortID(id string) string { return strings.TrimPrefix(id, "ext.") }

// Info describes a loaded extension for the management page.
type Info struct {
	Manifest extapi.Manifest `json:"manifest"`
	Enabled  bool            `json:"enabled"`
	Active   bool            `json:"active"`
	Error    string          `json:"error,omitempty"`
}

// Register loads a built-in extension; it is activated unless disabled.
// An activation failure is recorded in Info.Error and returned.
func (m *Manager) Register(ext extapi.Extension) error {
	man := ext.Manifest()
	if !strings.HasPrefix(man.ID, "ext.") || len(man.ID) <= 4 || strings.ContainsAny(man.ID, "/\\ ") {
		return fmt.Errorf("exthost: bad extension id %q", man.ID)
	}
	m.mu.Lock()
	if _, dup := m.exts[man.ID]; dup {
		m.mu.Unlock()
		return fmt.Errorf("exthost: %s already registered", man.ID)
	}
	e := &entry{ext: ext, man: man}
	e.host = &host{m: m, id: man.ID, perms: permSet(man.Permissions), man: man}
	e.enabled = m.isEnabledLocked(man.ID)
	m.exts[man.ID] = e
	m.order = append(m.order, man.ID)
	m.mu.Unlock()
	if !e.enabled {
		return nil
	}
	return m.activate(e)
}

func (m *Manager) isEnabledLocked(id string) bool {
	v, ok := m.enabled[id]
	return !ok || v
}

func (m *Manager) activate(e *entry) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("exthost: %s panicked in Activate: %v", e.man.ID, r)
		}
		m.mu.Lock()
		if err != nil {
			e.err, e.active = err.Error(), false
		} else {
			e.err, e.active = "", true
		}
		m.mu.Unlock()
		if err != nil {
			m.log.Error("extension activation failed", "ext", e.man.ID, "err", err)
		}
	}()
	if m.d.Artifacts != nil {
		for _, k := range e.man.Contributes.ArtifactKinds {
			m.d.Artifacts.RegisterKind(k)
		}
	}
	return e.ext.Activate(context.Background(), e.host)
}

func (m *Manager) deactivate(e *entry) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("extension panicked in Deactivate", "ext", e.man.ID, "panic", r)
		}
	}()
	if e.active {
		_ = e.ext.Deactivate()
	}
	e.host.closeSubs()
	m.mu.Lock()
	e.active = false
	m.mu.Unlock()
}

// SetEnabled persists the flag and activates/deactivates the extension.
func (m *Manager) SetEnabled(id string, on bool) error {
	m.mu.Lock()
	e, ok := m.exts[id]
	if !ok {
		m.mu.Unlock()
		return ErrUnknownExt
	}
	m.enabled[id] = on
	e.enabled = on
	err := m.saveLocked()
	was := e.active
	m.mu.Unlock()
	if err != nil {
		return err
	}
	switch {
	case on && !was:
		return m.activate(e)
	case !on && was:
		m.deactivate(e)
	}
	return nil
}

func (m *Manager) saveLocked() error {
	b, _ := json.MarshalIndent(m.enabled, "", "  ")
	if err := os.MkdirAll(filepath.Dir(m.state), 0o755); err != nil {
		return err
	}
	tmp := m.state + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, m.state)
}

// Extensions lists every registered extension in registration order.
func (m *Manager) Extensions() []Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Info, 0, len(m.order))
	for _, id := range m.order {
		e := m.exts[id]
		out = append(out, Info{Manifest: e.man, Enabled: e.enabled, Active: e.active, Error: e.err})
	}
	return out
}

// Close deactivates every extension.
func (m *Manager) Close() {
	m.mu.Lock()
	var es []*entry
	for _, id := range m.order {
		es = append(es, m.exts[id])
	}
	m.mu.Unlock()
	for _, e := range es {
		m.deactivate(e)
	}
}

func (m *Manager) activeEntries() []*entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*entry
	for _, id := range m.order {
		if e := m.exts[id]; e.active {
			out = append(out, e)
		}
	}
	return out
}

// ---------------------------------------------------------------- commands

// CommandInfo is a palette entry.
type CommandInfo struct {
	Ext        string `json:"ext"`
	ID         string `json:"id"`
	Title      string `json:"title"`
	Keybinding string `json:"keybinding,omitempty"`
}

// Commands lists commands of active extensions.
func (m *Manager) Commands() []CommandInfo {
	var out []CommandInfo
	for _, e := range m.activeEntries() {
		for _, c := range e.man.Contributes.Commands {
			out = append(out, CommandInfo{Ext: e.man.ID, ID: c.ID, Title: c.Title, Keybinding: c.Keybinding})
		}
	}
	return out
}

// RunCommand runs a command by id with the user's focus context.
func (m *Manager) RunCommand(ctx context.Context, id string, cc extapi.CommandContext) (err error) {
	for _, e := range m.activeEntries() {
		for _, c := range e.man.Contributes.Commands {
			if c.ID != id || c.Run == nil {
				continue
			}
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("exthost: command %s panicked: %v", id, r)
				}
			}()
			return c.Run(ctx, e.host, cc)
		}
	}
	return fmt.Errorf("%w: %s", ErrUnknownCommand, id)
}

// ---------------------------------------------------------------- MCP tools

// ToolDef is one MCP tool as shown to agents.
type ToolDef struct {
	Name        string          `json:"name"` // "<short id>_<tool>"
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ToolResult is the text result of a tool call.
type ToolResult struct {
	Text    string
	IsError bool
}

// ToolName builds the agent-visible name for an extension tool.
func ToolName(extID, tool string) string { return shortID(extID) + "_" + tool }

// Tools lists MCP tools of active extensions, sorted by name.
func (m *Manager) Tools() []ToolDef {
	var out []ToolDef
	for _, e := range m.activeEntries() {
		for _, t := range e.man.Contributes.MCPTools {
			schema := t.InputSchema
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object"}`)
			}
			out = append(out, ToolDef{Name: ToolName(e.man.ID, t.Name), Description: t.Description, InputSchema: schema})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *Manager) findTool(name string) (*entry, extapi.MCPTool, bool) {
	for _, e := range m.activeEntries() {
		for _, t := range e.man.Contributes.MCPTools {
			if ToolName(e.man.ID, t.Name) == name {
				return e, t, true
			}
		}
	}
	return nil, extapi.MCPTool{}, false
}

// CallTool routes "<short id>_<tool>" to its extension. A failing handler (or
// a panic) yields ToolResult{IsError:true} with a nil error; only an unknown
// tool returns ErrUnknownTool.
func (m *Manager) CallTool(ctx context.Context, caller model.ID, name string, input json.RawMessage) (res ToolResult, err error) {
	e, t, ok := m.findTool(name)
	if !ok || t.Handle == nil {
		return ToolResult{}, fmt.Errorf("%w: %s", ErrUnknownTool, name)
	}
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("extension tool panicked", "tool", name, "panic", r)
			res, err = ToolResult{Text: fmt.Sprintf("tool %s crashed: %v", name, r), IsError: true}, nil
		}
	}()
	v, herr := t.Handle(ctx, e.host, caller, input)
	if herr != nil {
		return ToolResult{Text: herr.Error(), IsError: true}, nil
	}
	return ToolResult{Text: renderResult(v)}, nil
}

func renderResult(v any) string {
	switch x := v.(type) {
	case nil:
		return "ok"
	case string:
		return x
	case []byte:
		return string(x)
	case json.RawMessage:
		return string(x)
	case fmt.Stringer:
		return x.String()
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// AsMCP exposes the tool surface to the bridge: list returns the current
// tools; call routes one (ErrUnknownTool when the name is not an extension
// tool, so the bridge can try core tools first/next).
func (m *Manager) AsMCP() (list func() []ToolDef, call func(ctx context.Context, session model.ID, name string, args json.RawMessage) (ToolResult, error)) {
	return m.Tools, m.CallTool
}

// ---------------------------------------------------------------- hooks

// Hook fans a normalized hook event out to every active extension that
// subscribed to ev.Name (or "*") and implements extapi.HookHandler. Each
// handler runs in its own goroutine under recover(); Hook returns when all
// are done or ctx ends.
func (m *Manager) Hook(ctx context.Context, ev model.HookEvent, session model.ID) {
	var wg sync.WaitGroup
	for _, e := range m.activeEntries() {
		hh, ok := e.ext.(extapi.HookHandler)
		if !ok || !subscribed(e.man.Contributes.Hooks, ev.Name) {
			continue
		}
		wg.Add(1)
		go func(e *entry, hh extapi.HookHandler) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					m.log.Error("extension hook panicked", "ext", e.man.ID, "hook", ev.Name, "panic", r)
				}
			}()
			hh.OnHook(ctx, e.host, ev, session)
		}(e, hh)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func subscribed(list []string, name string) bool {
	for _, h := range list {
		if h == name || h == "*" {
			return true
		}
	}
	return false
}

// Start subscribes to EvHook on the bus and dispatches until ctx ends.
func (m *Manager) Start(ctx context.Context) {
	if m.d.Bus == nil {
		return
	}
	ch, cancel := m.d.Bus.Subscribe(model.EvHook)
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
				var he model.HookEvent
				if json.Unmarshal(ev.Data, &he) == nil {
					m.Hook(ctx, he, ev.Session)
				}
			}
		}
	}()
}

// ---------------------------------------------------------------- views

// View is a panel or tab contributed by an extension.
type View struct {
	Ext   string       `json:"ext"`
	Panel extapi.Panel `json:"panel"`
	Tab   bool         `json:"tab"`
}

// Views lists panels and tabs of active extensions.
func (m *Manager) Views() []View {
	var out []View
	for _, e := range m.activeEntries() {
		for _, p := range e.man.Contributes.Panels {
			out = append(out, View{Ext: e.man.ID, Panel: p})
		}
		for _, p := range e.man.Contributes.Tabs {
			out = append(out, View{Ext: e.man.ID, Panel: p, Tab: true})
		}
	}
	return out
}

// ---------------------------------------------------------------- page calls and assets

// ErrNoViewHandler is returned by HandleView for an extension that does not
// implement extapi.ViewHandler.
var ErrNoViewHandler = errors.New("exthost: extension has no view handler")

// HandleView routes a page call (cce.Call "ext.call") to the extension's
// extapi.ViewHandler. view is the calling panel/tab id and may be empty.
func (m *Manager) HandleView(ctx context.Context, extID, view, method string, args json.RawMessage) (res any, err error) {
	var e *entry
	for _, x := range m.activeEntries() {
		if x.man.ID == extID {
			e = x
		}
	}
	if e == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownExt, extID)
	}
	vh, ok := e.ext.(extapi.ViewHandler)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoViewHandler, extID)
	}
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("extension view call panicked", "ext", extID, "method", method, "panic", r)
			res, err = nil, fmt.Errorf("exthost: %s.%s crashed: %v", extID, method, r)
		}
	}()
	return vh.HandleView(ctx, e.host, view, method, args)
}

// KindInfo is an artifact kind contributed by an extension.
type KindInfo struct {
	Ext   string             `json:"ext"`
	Kind  model.ArtifactKind `json:"kind"`
	Title string             `json:"title"`
	Entry string             `json:"entry"`
}

// ArtifactKinds lists the artifact kinds of active extensions.
func (m *Manager) ArtifactKinds() []KindInfo {
	var out []KindInfo
	for _, e := range m.activeEntries() {
		for _, k := range e.man.Contributes.ArtifactKinds {
			out = append(out, KindInfo{Ext: e.man.ID, Kind: k.Kind, Title: k.Title, Entry: k.Entry})
		}
	}
	return out
}

// Asset area names used in /ext/<extension id>/<area>/<id>/<path> URLs.
const (
	AreaPanel = "panel" // panels and tabs; id is the view id
	AreaKind  = "kind"  // artifact renderers; id is the artifact kind
)

// Asset returns one file of an active extension's web assets (a panel or tab
// view, or an artifact kind renderer).
func (m *Manager) Asset(extID, area, id, name string) ([]byte, bool) {
	name = strings.TrimPrefix(name, "/")
	for _, e := range m.activeEntries() {
		if e.man.ID != extID {
			continue
		}
		var sets []map[string][]byte
		switch area {
		case AreaPanel:
			for _, p := range e.man.Contributes.Panels {
				if p.ID == id {
					sets = append(sets, p.Assets)
				}
			}
			for _, p := range e.man.Contributes.Tabs {
				if p.ID == id {
					sets = append(sets, p.Assets)
				}
			}
		case AreaKind:
			for _, k := range e.man.Contributes.ArtifactKinds {
				if string(k.Kind) == id {
					sets = append(sets, k.Assets)
				}
			}
		}
		for _, s := range sets {
			if b, ok := s[name]; ok {
				return b, true
			}
		}
	}
	return nil, false
}

// ---------------------------------------------------------------- Host

func permSet(ps []extapi.Permission) map[extapi.Permission]bool {
	s := map[extapi.Permission]bool{}
	for _, p := range ps {
		s[p] = true
	}
	return s
}

type host struct {
	m     *Manager
	id    string
	man   extapi.Manifest
	perms map[extapi.Permission]bool

	mu   sync.Mutex
	subs []func()
}

var _ extapi.Host = (*host)(nil)

func (h *host) need(op string, any ...extapi.Permission) error {
	for _, p := range any {
		if h.perms[p] {
			return nil
		}
	}
	return &PermissionError{Ext: h.id, Perm: any[0], Op: op}
}

func (h *host) deny(err error) {
	h.m.log.Warn("extension call denied", "ext", h.id, "err", err)
}

func (h *host) closeSubs() {
	h.mu.Lock()
	subs := h.subs
	h.subs = nil
	h.mu.Unlock()
	for _, c := range subs {
		c()
	}
}

func (h *host) Projects() extapi.ProjectsAPI   { return projectsAPI{h} }
func (h *host) Agents() extapi.AgentsAPI       { return agentsAPI{h} }
func (h *host) Sessions() extapi.SessionsAPI   { return sessionsAPI{h} }
func (h *host) Tasks() extapi.TasksAPI         { return tasksAPI{h} }
func (h *host) Artifacts() extapi.ArtifactsAPI { return artifactsAPI{h} }
func (h *host) UI() extapi.UIAPI               { return uiAPI{h} }
func (h *host) Events() extapi.EventsAPI       { return eventsAPI{h} }
func (h *host) Log() *slog.Logger              { return h.m.log.With("ext", h.id) }

// Storage is ~/.cce/ext/<short id>, created on demand.
func (h *host) Storage() string { return paths.Ext(shortID(h.id)) }

// Settings decodes the extension's section into v. No section leaves v untouched.
func (h *host) Settings(v any) error {
	if h.m.d.Settings == nil {
		return nil
	}
	raw, ok := h.m.d.Settings.Section(h.id)
	if !ok || raw == nil {
		return nil
	}
	return decodeSettings(raw, v)
}

func decodeSettings(raw any, v any) error {
	var text []byte
	switch x := raw.(type) {
	case json.RawMessage:
		text = x
	case []byte:
		text = x
	case string:
		text = []byte(x)
	default:
		b, err := json.Marshal(raw)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, v)
	}
	t := bytes.TrimSpace(text)
	if len(t) == 0 {
		return nil
	}
	if t[0] == '{' {
		return json.Unmarshal(t, v)
	}
	var generic map[string]any
	if _, err := toml.Decode(string(t), &generic); err != nil {
		return err
	}
	b, err := json.Marshal(generic)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type projectsAPI struct{ h *host }

func (a projectsAPI) List() []model.Project {
	if err := a.h.need("Projects.List", extapi.PermReadProject, extapi.PermWriteProject); err != nil {
		a.h.deny(err)
		return nil
	}
	return a.h.m.d.Projects.List()
}
func (a projectsAPI) Get(id model.ID) (model.Project, bool) {
	if err := a.h.need("Projects.Get", extapi.PermReadProject, extapi.PermWriteProject); err != nil {
		a.h.deny(err)
		return model.Project{}, false
	}
	return a.h.m.d.Projects.Get(id)
}

type agentsAPI struct{ h *host }

func (a agentsAPI) List(ctx context.Context) ([]extapi.AgentInfo, error) {
	if err := a.h.need("Agents.List", extapi.PermCallModels); err != nil {
		return nil, err
	}
	return a.h.m.d.Agents.List(ctx)
}
func (a agentsAPI) Complete(ctx context.Context, req extapi.CompleteRequest) (extapi.CompleteResponse, error) {
	if err := a.h.need("Agents.Complete", extapi.PermCallModels); err != nil {
		return extapi.CompleteResponse{}, err
	}
	return a.h.m.d.Agents.Complete(ctx, req)
}

type sessionsAPI struct{ h *host }

func (a sessionsAPI) List() []model.Session {
	if err := a.h.need("Sessions.List", extapi.PermReadProject, extapi.PermWriteProject); err != nil {
		a.h.deny(err)
		return nil
	}
	return a.h.m.d.Sessions.List()
}
func (a sessionsAPI) Get(id model.ID) (model.Session, bool) {
	if err := a.h.need("Sessions.Get", extapi.PermReadProject, extapi.PermWriteProject); err != nil {
		a.h.deny(err)
		return model.Session{}, false
	}
	return a.h.m.d.Sessions.Get(id)
}
func (a sessionsAPI) Send(id model.ID, text string, queue bool) error {
	if err := a.h.need("Sessions.Send", extapi.PermWriteProject); err != nil {
		return err
	}
	return a.h.m.d.Sessions.Send(id, text, queue)
}
func (a sessionsAPI) Output(id model.ID, limit int) []model.OutputItem {
	if err := a.h.need("Sessions.Output", extapi.PermReadProject, extapi.PermWriteProject); err != nil {
		a.h.deny(err)
		return nil
	}
	return a.h.m.d.Sessions.Output(id, limit)
}

type tasksAPI struct{ h *host }

func (a tasksAPI) Propose(ctx context.Context, from model.ID, p extapi.Proposal) (model.Task, error) {
	if err := a.h.need("Tasks.Propose", extapi.PermWriteProject); err != nil {
		return model.Task{}, err
	}
	return a.h.m.d.Tasks.Propose(ctx, from, p)
}
func (a tasksAPI) Get(id model.ID) (model.Task, bool) {
	if err := a.h.need("Tasks.Get", extapi.PermReadProject, extapi.PermWriteProject); err != nil {
		a.h.deny(err)
		return model.Task{}, false
	}
	return a.h.m.d.Tasks.Get(id)
}
func (a tasksAPI) Wait(ctx context.Context, id model.ID) (model.Task, error) {
	if err := a.h.need("Tasks.Wait", extapi.PermReadProject, extapi.PermWriteProject); err != nil {
		return model.Task{}, err
	}
	return a.h.m.d.Tasks.Wait(ctx, id)
}
func (a tasksAPI) Supplement(id model.ID, s model.Supplement) error {
	if err := a.h.need("Tasks.Supplement", extapi.PermWriteProject); err != nil {
		return err
	}
	return a.h.m.d.Tasks.Supplement(id, s)
}

type artifactsAPI struct{ h *host }

func (a artifactsAPI) Create(ctx context.Context, art model.Artifact) (model.Artifact, error) {
	if err := a.h.need("Artifacts.Create", extapi.PermWriteArtifacts); err != nil {
		return model.Artifact{}, err
	}
	if len(art.Versions) > 0 && art.Versions[0].Author == "" {
		art.Versions[0].Author = a.h.id
	}
	return a.h.m.d.Artifacts.Create(ctx, art)
}
func (a artifactsAPI) Update(ctx context.Context, id model.ID, v model.ArtifactVersion) (model.Artifact, error) {
	if err := a.h.need("Artifacts.Update", extapi.PermWriteArtifacts); err != nil {
		return model.Artifact{}, err
	}
	if v.Author == "" {
		v.Author = a.h.id
	}
	return a.h.m.d.Artifacts.Update(ctx, id, v)
}
func (a artifactsAPI) Get(id model.ID) (model.Artifact, bool) {
	if err := a.h.need("Artifacts.Get", extapi.PermWriteArtifacts, extapi.PermReadProject); err != nil {
		a.h.deny(err)
		return model.Artifact{}, false
	}
	return a.h.m.d.Artifacts.Get(id)
}

type uiAPI struct{ h *host }

func (u uiAPI) sink() UISink { return u.h.m.d.UI }

func (u uiAPI) Notify(n model.Notification) {
	if s := u.sink(); s != nil {
		s.Notify(u.h.id, n)
	}
}
func (u uiAPI) SetStatus(itemID, text string) {
	for _, it := range u.h.man.Contributes.StatusItems {
		if it.ID == itemID {
			if s := u.sink(); s != nil {
				s.SetStatus(u.h.id, itemID, text)
			}
			return
		}
	}
	u.h.deny(fmt.Errorf("undeclared status item %q", itemID))
}
func (u uiAPI) Decorate(session model.ID, item model.OutputItem) {
	if item.Source == "" {
		item.Source = u.h.id
	}
	if item.Kind == "" {
		item.Kind = model.OutNotice
	}
	if s := u.sink(); s != nil {
		s.Decorate(u.h.id, session, item)
	}
}
func (u uiAPI) Post(viewID string, msg any) error {
	declared := false
	for _, p := range append(append([]extapi.Panel{}, u.h.man.Contributes.Panels...), u.h.man.Contributes.Tabs...) {
		if p.ID == viewID {
			declared = true
		}
	}
	if !declared {
		return fmt.Errorf("exthost: %s has no panel or tab %q", u.h.id, viewID)
	}
	s := u.sink()
	if s == nil {
		return errors.New("exthost: no UI attached")
	}
	return s.Post(u.h.id, viewID, msg)
}
func (u uiAPI) Confirm(ctx context.Context, title, body string) (bool, error) {
	s := u.sink()
	if s == nil {
		return false, errors.New("exthost: no UI attached")
	}
	return s.Confirm(ctx, u.h.id, title, body)
}

type eventsAPI struct{ h *host }

// Subscribe is free; subscriptions end when the extension is deactivated.
func (e eventsAPI) Subscribe(kinds ...model.EventKind) (<-chan model.Event, func()) {
	if e.h.m.d.Bus == nil {
		ch := make(chan model.Event)
		close(ch)
		return ch, func() {}
	}
	ch, cancel := e.h.m.d.Bus.Subscribe(kinds...)
	e.h.mu.Lock()
	e.h.subs = append(e.h.subs, cancel)
	e.h.mu.Unlock()
	return ch, cancel
}

// Publish is restricted to EvExtension events, stamped with the extension id.
func (e eventsAPI) Publish(ev model.Event) {
	if e.h.m.d.Bus == nil {
		return
	}
	ev.Kind = model.EvExtension
	ev.Source = e.h.id
	e.h.m.d.Bus.Publish(ev)
}
