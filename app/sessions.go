package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/transcript"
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
	tailing bool // a transcript tail loop runs for this session

	argv    string    // launch command line as logged (crash log)
	started time.Time // when the agent was launched
	crash   *crashInfo

	titlePri  int    // priority of the source of sess.Title, see setTitle
	liveModel string // model the agent reported running (statusLine), "" = unknown

	req     core.OpenRequest // what the session was opened with (restore, resume fallback)
	resumed bool             // opened with Resume: a quick failure falls back to a fresh start
	dormant bool             // restored tab whose agent is not started yet (see Wake)
	waking  bool
	notice  string // shown once the dormant tab has started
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
	ctx context.Context // set by Watch; ends the transcript tail loops

	submitDelay time.Duration
	// onChange is called (without locks held) when the session list or a
	// state changed, so the UI can redraw.
	onChange func()
	now      func() time.Time

	store    *sessionStore // sessions.json, nil until EnablePersist
	frozen   bool          // set on shutdown: closing tabs must not rewrite sessions.json
	active   model.ID      // active tab, for sessions.json
	onNotice func(string)  // surfaces a notice to the user (toast)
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
	m.persist()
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
	return m.open(ctx, req, "")
}

// open starts a session; a non-empty id reuses that tab (restore): the entry
// already registered under it is replaced in place.
func (m *Manager) open(ctx context.Context, req core.OpenRequest, id model.ID) (model.Session, error) {
	if req.Agent.UsesACP() {
		return m.openACP(ctx, req, id)
	}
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
	if id == "" {
		id = model.NewID("s")
	}
	lr := core.LaunchRequest{
		Agent: req.Agent, Model: req.Model, Dir: dir, ExtraDirs: extra, Session: id,
		Prompt: req.Prompt, Images: req.Images, Resume: req.Resume,
		Interactive: true, RelayExe: m.relayExe(), Task: req.Task, Project: req.Project,
	}
	if req.Task != "" && m.deps.Tasks != nil {
		if t, ok := m.deps.Tasks.Get(req.Task); ok {
			lr.Depth = t.Depth
		}
	}
	if req.Agent == model.AgentClaude && m.deps.PluginArgs != nil {
		lr.ExtraArgs = m.deps.PluginArgs() // skills: --plugin-dir
	}
	plan, err := m.deps.Agents.Launch(ctx, lr)
	if err != nil {
		return model.Session{}, err
	}
	if len(plan.Argv) == 0 {
		return model.Session{}, errors.New("app: launch plan has no command")
	}
	log.Printf("cc-engine: launch %s %s (task %q depth %d): %s", req.Agent, id, req.Task, lr.Depth, logArgv(plan.Argv))
	title, titlePri := req.Title, titleExplicit
	if title == "" {
		title, titlePri = agentNames[req.Agent], titleFallback
		if title == "" {
			title = string(req.Agent)
		}
	}
	sess := model.Session{
		ID: id, Title: title, Agent: req.Agent, Model: req.Model, Project: req.Project,
		Folder: req.Folder, Dir: dir, Worktree: req.Worktree, Branch: req.Branch, Task: req.Task,
		State: model.StateIdle, Created: m.now(), AgentRef: req.Resume,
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
		OnTitle: func(t string) { m.setTitle(id, cleanOSCTitle(t, req.Agent), titleOSC) },
		OnExit:  func(code int) { m.exited(id, code) },
	})
	if err != nil {
		if plan.Cleanup != nil {
			plan.Cleanup()
		}
		return model.Session{}, err
	}
	m.install(id, &entry{sess: sess, term: term, cleanup: plan.Cleanup, argv: logArgv(plan.Argv), started: m.now(), titlePri: titlePri, req: req, resumed: req.Resume != ""})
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

// logArgv renders an argv for the log: long arguments (the prompt) are cut.
func logArgv(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if r := []rune(a); len(r) > 120 {
			a = string(r[:120]) + fmt.Sprintf("…(%d chars)", len(r))
		}
		parts[i] = strconv.Quote(a)
	}
	return strings.Join(parts, " ")
}

func (m *Manager) exited(id model.ID, code int) {
	if m.resumeFailed(id, code) {
		return
	}
	if code != 0 {
		m.recordCrash(id, code)
	}
	st := model.StateDone
	if code != 0 {
		st = model.StateError
	}
	m.SetState(id, st)
	if s, ok := m.Get(id); ok {
		note := "session ended"
		ts := model.TaskDone
		if code != 0 {
			ts, note = model.TaskFailed, fmt.Sprintf("session exited with code %d", code)
		}
		m.finishTask(s.Task, ts, note)
	}
	m.publish(model.EvSessionExited, id, map[string]int{"code": code})
}

// Close ends a session: closes the PTY, runs the plan cleanup, drops the tab.
func (m *Manager) Close(id model.ID) {
	m.CloseACP(id) // only stops the ACP host (no-op for native sessions)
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
	m.freeze() // the tabs stay in sessions.json: they come back on the next launch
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
	if ok, err := m.SendACP(id, text, queue); ok {
		return err
	}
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
	var sess model.Session
	known := false
	startTail := false
	if e, ok := m.entries[id]; ok {
		known = true
		if h.AgentRef != "" {
			e.sess.AgentRef = h.AgentRef
		}
		if h.Transcript == "" && e.sess.Agent == model.AgentOpenCode && e.sess.AgentRef != "" {
			// opencode hooks carry no transcript path; its session lives in opencode.db
			h.Transcript = transcript.OpenCodeRef("", e.sess.AgentRef)
		}
		if h.Transcript != "" {
			e.sess.Transcript = h.Transcript
			if !e.tailing {
				e.tailing, startTail = true, true
			}
		}
		sess = e.sess
	}
	m.mu.Unlock()
	if st, ok := stateFromHook(h); ok {
		m.SetState(id, st)
	}
	if !known {
		return
	}
	if h.Name == "UserPromptSubmit" {
		m.setTitle(id, promptTitle(h.Prompt), titlePrompt)
	}
	if sess.Transcript != "" {
		m.ingest(sess)
		if startTail {
			if w, ok := m.deps.Output.(liveWatcher); ok {
				ctx := m.ctx
				if ctx == nil {
					ctx = context.Background()
				}
				_ = w.Watch(ctx, id, sess.Agent, sess.Transcript)
			} else {
				go m.tail(id)
			}
		}
	}
	m.hookTask(sess, h)
}

// liveWatcher is implemented by outputs that tail a transcript on file change
// (transcript.Store); others fall back to polling in tail.
type liveWatcher interface {
	Watch(ctx context.Context, session model.ID, agent model.AgentID, path string) error
}

// ingest reads what the agent appended to its transcript into the output pane.
func (m *Manager) ingest(s model.Session) {
	if m.deps.Output == nil || s.Transcript == "" {
		return
	}
	if err := m.deps.Output.Ingest(s.ID, s.Agent, s.Transcript); err != nil && !errors.Is(err, fs.ErrNotExist) { // the agent creates the file lazily
		log.Printf("cc-engine: ingest %s: %v", s.ID, err)
	}
}

// tailInterval is how often a session's transcript is polled between hooks.
var tailInterval = 1500 * time.Millisecond

// tail polls the transcript of a session until the session is closed or the
// app stops, so the output pane keeps up between hook events.
func (m *Manager) tail(id model.ID) {
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	tk := time.NewTicker(tailInterval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
		s, ok := m.Get(id)
		if !ok {
			return
		}
		m.ingest(s)
	}
}

// hookTask maps a hook of a task's session to the task state: working
// (running), waiting on the user (blocked), session ended (done unless the
// agent reported otherwise).
func (m *Manager) hookTask(s model.Session, h model.HookEvent) {
	if s.Task == "" || m.deps.Tasks == nil {
		return
	}
	switch h.Name {
	case "UserPromptSubmit", "PreToolUse", "PostToolUse":
		m.setTaskState(s.Task, model.TaskRunning, s.ID)
	case "Notification":
		if st, ok := stateFromHook(h); ok && st == model.StateBlocked {
			m.setTaskState(s.Task, model.TaskBlocked, s.ID)
		}
	case "SessionEnd":
		m.finishTask(s.Task, model.TaskDone, "session ended")
	}
}

// setTaskState reports a state change to the task engine (only on change, so
// per-tool hooks do not rewrite the task file each time).
func (m *Manager) setTaskState(task model.ID, st model.TaskState, session model.ID) {
	t, ok := m.deps.Tasks.Get(task)
	if !ok || t.State == st || t.State == model.TaskProposed {
		return
	}
	_ = m.deps.Tasks.Update(model.Task{ID: task, State: st, Session: session})
}

// finishTask ends a task whose session ended without a task_report. A task
// that already reached a terminal state (reported, cancelled) is left alone
// by the engine.
func (m *Manager) finishTask(task model.ID, st model.TaskState, note string) {
	if task == "" || m.deps.Tasks == nil {
		return
	}
	t, ok := m.deps.Tasks.Get(task)
	if !ok {
		return
	}
	res := ""
	if t.Result == "" {
		res = note
	}
	_ = m.deps.Tasks.Update(model.Task{ID: task, State: st, Result: res})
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
	m.ctx = ctx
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

// Tab title sources, lowest to highest priority. A source only replaces the
// title when its priority is at least that of the current one, except the
// first prompt, which is set once (a later prompt must not overwrite it).
const (
	titleFallback = iota // agent name
	titlePrompt          // first user prompt
	titleOSC             // title the agent set through OSC 0/2
	titleExplicit        // task / dialog title
)

// setTitle updates a tab title live. Empty titles are ignored.
func (m *Manager) setTitle(id model.ID, title string, pri int) {
	title = strings.TrimSpace(title)
	if title == "" {
		return
	}
	m.mu.Lock()
	e, ok := m.entries[id]
	if !ok || pri < e.titlePri || (pri == titlePrompt && e.titlePri >= titlePrompt) || e.sess.Title == title {
		m.mu.Unlock()
		return
	}
	e.sess.Title, e.titlePri = title, pri
	m.mu.Unlock()
	m.changed()
}

// promptTitle shortens a user prompt to a tab title. Slash commands say
// nothing about the work and are skipped.
func promptTitle(p string) string {
	p = strings.Join(strings.Fields(p), " ")
	if p == "" || strings.HasPrefix(p, "/") {
		return ""
	}
	return ellipsize(p, 60)
}

// ellipsize cuts s to n runes, adding an ellipsis.
func ellipsize(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// cleanOSCTitle strips the spinner / status glyphs agents put in front of
// the terminal title and drops generic titles ("Claude Code", a shell path).
func cleanOSCTitle(t string, agent model.AgentID) string {
	t = strings.TrimSpace(strings.TrimLeftFunc(t, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '[' && r != '('
	}))
	l := strings.ToLower(t)
	switch {
	case t == "", l == "claude", l == "claude code", l == "codex", l == "opencode", l == "grok", l == strings.ToLower(agentNames[agent]),
		strings.HasSuffix(l, ".exe"), strings.Contains(t, ":\\"), strings.HasPrefix(t, "/"):
		return ""
	}
	return t
}

// SetLiveModel records the model an agent reported running (the statusLine
// JSON); label is a display name such as "Claude Opus 5.5".
func (m *Manager) SetLiveModel(id model.ID, label string) {
	m.mu.Lock()
	e, ok := m.entries[id]
	if !ok || e.liveModel == label || label == "" {
		m.mu.Unlock()
		return
	}
	e.liveModel = label
	m.mu.Unlock()
	m.changed()
}

// LiveModel is the model the session's agent reported, "" when unknown.
func (m *Manager) LiveModel(id model.ID) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[id]; ok {
		return e.liveModel
	}
	return ""
}
