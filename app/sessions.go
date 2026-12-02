package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ptyConn is the part of a PTY-backed terminal the session manager drives.
// *terminal.Terminal satisfies it.
type ptyConn interface {
	Paste(text string)
	Send(data []byte)
	Close() error
}

// termSpec describes the terminal to start for a session.
type termSpec struct {
	Session model.ID
	Agent   model.AgentID
	Command []string
	Dir     string
	Env     []string
	OnTitle func(title string)
	OnExit  func(code int)
}

// termFactory starts a terminal. The real one (term.go) uses plugins/terminal;
// tests use a fake. The returned value may also be the concrete terminal for
// the view, kept by the manager as entry.term.
type termFactory func(spec termSpec) (ptyConn, error)

type entry struct {
	sess    model.Session
	term    ptyConn
	queue   []string
	cleanup func()
}

// Manager implements core.Sessions: it owns the session list, the PTYs, the
// idle tracking from hook events and the queue of held sends.
type Manager struct {
	deps    *Deps
	newTerm termFactory

	mu      sync.Mutex
	entries map[model.ID]*entry
	order   []model.ID

	// submitDelay separates the bracketed paste from the Enter that submits it.
	submitDelay time.Duration
	// onChange is called (without locks held) when the session list or a
	// state changed, so the UI can redraw.
	onChange func()
	now      func() time.Time
}

var _ core.Sessions = (*Manager)(nil)

// NewManager creates a session manager. newTerm must not be nil.
func NewManager(deps *Deps, newTerm termFactory) *Manager {
	return &Manager{
		deps:        deps,
		newTerm:     newTerm,
		entries:     map[model.ID]*entry{},
		submitDelay: 80 * time.Millisecond,
		now:         time.Now,
	}
}

func (m *Manager) changed() {
	if m.onChange != nil {
		m.onChange()
	}
}

// List returns the sessions in opening order.
func (m *Manager) List() []model.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]model.Session, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.entries[id].sess)
	}
	return out
}

func (m *Manager) Get(id model.ID) (model.Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[id]
	if !ok {
		return model.Session{}, false
	}
	return e.sess, true
}

// Terminal returns the PTY of a session (the concrete value the factory made).
func (m *Manager) Terminal(id model.ID) ptyConn {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[id]; ok {
		return e.term
	}
	return nil
}

// Queued returns how many sends are held for the session.
func (m *Manager) Queued(id model.ID) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[id]; ok {
		return len(e.queue)
	}
	return 0
}

func (m *Manager) Output(id model.ID, limit int) []model.OutputItem {
	if m.deps.Output == nil {
		return nil
	}
	return m.deps.Output.List(id, limit)
}

func (m *Manager) publish(kind model.EventKind, id model.ID, data any) {
	if m.deps.Bus == nil {
		return
	}
	var raw json.RawMessage
	if data != nil {
		raw, _ = json.Marshal(data)
	}
	m.deps.Bus.Publish(model.Event{Kind: kind, Session: id, Source: "core", Data: raw})
}

func (m *Manager) relayExe() string {
	if m.deps.RelayExe != "" {
		return m.deps.RelayExe
	}
	exe, _ := os.Executable()
	return exe
}

// Open starts a new session tab.
func (m *Manager) Open(ctx context.Context, req core.OpenRequest) (model.Session, error) {
	if m.deps.Agents == nil {
		return model.Session{}, errors.New("app: no agents service")
	}
	if req.Agent == "" {
		req.Agent = model.AgentClaude
	}
	dir := req.Dir
	if dir == "" {
		dir = req.Folder
	}
	if dir == "" {
		return model.Session{}, errors.New("app: session needs a folder")
	}
	var extra []string
	if m.deps.Projects != nil && req.Project != "" {
		if p, ok := m.deps.Projects.Get(req.Project); ok {
			for _, f := range p.Folders {
				if sameDir(f.Path, dir) || sameDir(f.Path, req.Folder) {
					continue
				}
				extra = append(extra, f.Path)
			}
		}
	}
	id := model.NewID("s")
	plan, err := m.deps.Agents.Launch(ctx, core.LaunchRequest{
		Agent: req.Agent, Model: req.Model, Dir: dir, ExtraDirs: extra, Session: id,
		Prompt: req.Prompt, Images: req.Images, Resume: req.Resume,
		Interactive: true, RelayExe: m.relayExe(),
	})
	if err != nil {
		return model.Session{}, err
	}
	if len(plan.Argv) == 0 {
		return model.Session{}, errors.New("app: launch plan has no command")
	}
	title := req.Title
	if title == "" {
		title = filepath.Base(dir)
	}
	sess := model.Session{
		ID: id, Title: title, Agent: req.Agent, Model: req.Model, Project: req.Project,
		Folder: req.Folder, Dir: dir, Worktree: req.Worktree, Branch: req.Branch, Task: req.Task,
		State: model.StateIdle, Created: m.now(),
	}
	if sess.Folder == "" {
		sess.Folder = dir
	}
	if req.Prompt != "" {
		sess.State = model.StateWorking
	}
	pdir := plan.Dir
	if pdir == "" {
		pdir = dir
	}
	term, err := m.newTerm(termSpec{
		Session: id, Agent: req.Agent, Command: plan.Argv, Dir: pdir, Env: plan.Env,
		// OSC titles are ignored: tab titles are task-first.
		OnExit: func(code int) { m.exited(id, code) },
	})
	if err != nil {
		if plan.Cleanup != nil {
			plan.Cleanup()
		}
		return model.Session{}, err
	}
	m.mu.Lock()
	m.entries[id] = &entry{sess: sess, term: term, cleanup: plan.Cleanup}
	m.order = append(m.order, id)
	m.mu.Unlock()
	m.publish(model.EvSessionStarted, id, sess)
	m.changed()
	return sess, nil
}

func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func (m *Manager) exited(id model.ID, code int) {
	st := model.StateDone
	if code != 0 {
		st = model.StateError
	}
	m.SetState(id, st)
	m.publish(model.EvSessionExited, id, map[string]int{"code": code})
}

// Close ends a session: closes the PTY, runs the plan cleanup, drops the tab.
func (m *Manager) Close(id model.ID) {
	m.mu.Lock()
	e, ok := m.entries[id]
	if ok {
		delete(m.entries, id)
		for i, x := range m.order {
			if x == id {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	if e.term != nil {
		_ = e.term.Close()
	}
	if e.cleanup != nil {
		e.cleanup()
	}
	m.changed()
}

// CloseAll closes every session (app quit).
func (m *Manager) CloseAll() {
	for _, s := range m.List() {
		m.Close(s.ID)
	}
}

// SetState records a session state; when it becomes idle the first held send
// is delivered.
func (m *Manager) SetState(id model.ID, st model.SessionState) {
	m.mu.Lock()
	e, ok := m.entries[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	prev := e.sess.State
	e.sess.State = st
	var next string
	deliver := false
	if st == model.StateIdle && len(e.queue) > 0 {
		next, e.queue = e.queue[0], e.queue[1:]
		deliver = true
	}
	term := e.term
	m.mu.Unlock()
	if prev != st {
		m.publish(model.EvSessionState, id, map[string]any{"state": st})
	}
	if deliver {
		m.deliver(id, term, next)
	}
	m.changed()
}

// Send types text into the session's native input as a bracketed paste and
// submits it. With queue set and the agent not idle, the text is held until
// the session next becomes idle (hook Stop). Without queue it is sent now
// (interrupt semantics).
func (m *Manager) Send(id model.ID, text string, queue bool) error {
	m.mu.Lock()
	e, ok := m.entries[id]
	if !ok {
		m.mu.Unlock()
		return errors.New("app: unknown session " + string(id))
	}
	if e.sess.State == model.StateDone || e.sess.State == model.StateError {
		m.mu.Unlock()
		return errors.New("app: session has ended")
	}
	if queue && (e.sess.State != model.StateIdle || len(e.queue) > 0) {
		e.queue = append(e.queue, text)
		m.mu.Unlock()
		m.changed()
		return nil
	}
	term := e.term
	m.mu.Unlock()
	m.deliver(id, term, text)
	return nil
}

func (m *Manager) deliver(id model.ID, term ptyConn, text string) {
	if term == nil {
		return
	}
	term.Paste(text)
	m.mu.Lock()
	if e, ok := m.entries[id]; ok {
		e.sess.State = model.StateWorking
	}
	m.mu.Unlock()
	submit := func() { term.Send([]byte("\r")) }
	if m.submitDelay <= 0 {
		submit()
	} else {
		time.AfterFunc(m.submitDelay, submit)
	}
	m.changed()
}

// HandleHook updates a session from a normalized hook event.
func (m *Manager) HandleHook(ev model.Event) {
	var h model.HookEvent
	if len(ev.Data) == 0 || json.Unmarshal(ev.Data, &h) != nil {
		return
	}
	id := ev.Session
	if id == "" {
		id = m.byCwd(h.Cwd)
	}
	if id == "" {
		return
	}
	m.mu.Lock()
	if e, ok := m.entries[id]; ok {
		if h.AgentRef != "" {
			e.sess.AgentRef = h.AgentRef
		}
		if h.Transcript != "" {
			e.sess.Transcript = h.Transcript
		}
	}
	m.mu.Unlock()
	if st, ok := stateFromHook(h); ok {
		m.SetState(id, st)
	}
}

func (m *Manager) byCwd(cwd string) model.ID {
	if cwd == "" {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range m.order {
		if sameDir(m.entries[id].sess.Dir, cwd) {
			return id
		}
	}
	return ""
}

// stateFromHook maps a hook to a tab state. Stop means the turn ended (idle,
// held sends flow); a Notification is the agent asking the user something:
// blocked, unless it is the idle "waiting for input" nudge.
func stateFromHook(h model.HookEvent) (model.SessionState, bool) {
	switch h.Name {
	case "Stop":
		return model.StateIdle, true
	case "Notification":
		if strings.Contains(strings.ToLower(h.Message), "waiting for your input") {
			return model.StateIdle, true
		}
		return model.StateBlocked, true
	case "UserPromptSubmit", "PreToolUse", "PostToolUse", "SessionStart":
		if h.Name == "SessionStart" {
			return model.StateIdle, true
		}
		return model.StateWorking, true
	case "SessionEnd":
		return model.StateDone, true
	}
	return "", false
}

// Watch consumes hook events from the bus until ctx ends.
func (m *Manager) Watch(ctx context.Context) {
	if m.deps.Bus == nil {
		return
	}
	ch, cancel := m.deps.Bus.Subscribe(model.EvHook)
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
				m.HandleHook(ev)
			}
		}
	}()
}
