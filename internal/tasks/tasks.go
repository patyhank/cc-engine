// Package tasks is the delegation engine: proposals with handoff packets,
// countdown/confirm, task tree, supplements queue (draft_wait), resume
// commands, persistence under ~/.cce/tasks.
//
// OWNER: agent "tasks". Implements core.Tasks. See docs/PLAN.md §2.
package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Config tunes the engine. Zero values pick the defaults noted.
type Config struct {
	MaxDepth         int           // delegation depth limit (default 3)
	DefaultAutoSendS int           // countdown when a proposal does not set one (0 = wait for the user)
	Tick             time.Duration // countdown poll interval (default 250ms)
}

// Deps are the injected services.
type Deps struct {
	Agents    core.Agents
	Worktrees core.Worktrees
	Sessions  core.Sessions
	Projects  core.Projects
	Bus       core.Bus
	Clock     core.Clock
	Runner    Runner
	Dir       string // task store; default paths.Tasks()
	RelayExe  string // passed to Agents.Launch for MCP/hook injection
	Config    Config
}

// RestartNote is appended to the result of tasks that were live when cc-engine exited.
const RestartNote = "interrupted: cc-engine restarted while this task was running"

type meta struct {
	Isolate   bool   `json:"isolate"`
	AutoSendS int    `json:"autoSendS"`
	AgentRef  string `json:"agentRef,omitempty"` // the CLI's own session id, for resume
	Branch    string `json:"branch,omitempty"`
	Hint      string `json:"hint,omitempty"` // branch name hint from the proposal
}

type record struct {
	Task model.Task `json:"task"`
	Meta meta       `json:"meta"`

	// runtime only
	proc        Process
	interrupted bool
	cancelled   bool
	held        bool
	deadline    time.Time
	remaining   time.Duration
	stop        chan struct{}
}

// Engine implements core.Tasks.
type Engine struct {
	d      Deps
	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.Mutex
	recs  map[model.ID]*record
	order []model.ID
	chg   chan struct{} // closed and replaced on every state change
}

var _ core.Tasks = (*Engine)(nil)

// New builds the engine and reloads persisted tasks. Tasks that were
// queued/running/blocked when the previous process exited become failed.
func New(d Deps) (*Engine, error) {
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.Config.MaxDepth <= 0 {
		d.Config.MaxDepth = 3
	}
	if d.Config.Tick <= 0 {
		d.Config.Tick = 250 * time.Millisecond
	}
	if d.Dir == "" {
		d.Dir = paths.Tasks()
	}
	if err := os.MkdirAll(d.Dir, 0o755); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := &Engine{d: d, ctx: ctx, cancel: cancel, recs: map[model.ID]*record{}, chg: make(chan struct{})}
	if err := e.load(); err != nil {
		cancel()
		return nil, err
	}
	return e, nil
}

// Close stops countdowns. Running headless processes are left to the Runner.
func (e *Engine) Close() { e.cancel() }

func (e *Engine) load() error {
	ents, err := os.ReadDir(e.d.Dir)
	if err != nil {
		return err
	}
	for _, en := range ents {
		if en.IsDir() || filepath.Ext(en.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(e.d.Dir, en.Name()))
		if err != nil {
			continue
		}
		var r record
		if json.Unmarshal(b, &r) != nil || r.Task.ID == "" {
			continue
		}
		switch r.Task.State {
		case model.TaskQueued, model.TaskRunning, model.TaskBlocked:
			r.Task.State = model.TaskFailed
			if r.Task.Result != "" {
				r.Task.Result += "\n\n"
			}
			r.Task.Result += RestartNote
			r.Task.Updated = e.d.Clock()
			e.recs[r.Task.ID] = &r
			e.save(&r)
		default:
			e.recs[r.Task.ID] = &r
		}
		e.order = append(e.order, r.Task.ID)
	}
	// stable by creation time
	for i := 1; i < len(e.order); i++ {
		for j := i; j > 0 && e.recs[e.order[j]].Task.Created.Before(e.recs[e.order[j-1]].Task.Created); j-- {
			e.order[j], e.order[j-1] = e.order[j-1], e.order[j]
		}
	}
	return nil
}

// save persists a record. Caller holds e.mu (or owns r exclusively).
func (e *Engine) save(r *record) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return
	}
	p := filepath.Join(e.d.Dir, string(r.Task.ID)+".json")
	tmp := p + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, p)
	}
}

// touch persists, wakes waiters and publishes. Caller holds e.mu.
func (e *Engine) touch(r *record) {
	r.Task.Updated = e.d.Clock()
	e.save(r)
	close(e.chg)
	e.chg = make(chan struct{})
	e.publishLocked(r.Task)
}

func (e *Engine) publishLocked(t model.Task) {
	if e.d.Bus == nil {
		return
	}
	b, _ := json.Marshal(t)
	e.d.Bus.Publish(model.Event{Kind: model.EvTask, Time: e.d.Clock(), Session: t.Session, Task: t.ID, Source: "core", Data: b})
}

// ---------------------------------------------------------------- queries

// List returns all tasks, oldest first.
func (e *Engine) List() []model.Task {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]model.Task, 0, len(e.order))
	for _, id := range e.order {
		out = append(out, cloneTask(e.recs[id].Task))
	}
	return out
}

// Get returns a task by id.
func (e *Engine) Get(id model.ID) (model.Task, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.recs[id]
	if !ok {
		return model.Task{}, false
	}
	return cloneTask(r.Task), true
}

// AgentRef returns the CLI's own session id captured for a headless task.
func (e *Engine) AgentRef(id model.ID) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r, ok := e.recs[id]; ok {
		return r.Meta.AgentRef
	}
	return ""
}

// Countdown reports the auto-send state of a proposed task.
func (e *Engine) Countdown(id model.ID) (remaining time.Duration, held, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, found := e.recs[id]
	if !found || r.Task.State != model.TaskProposed || (r.deadline.IsZero() && !r.held) {
		return 0, false, false
	}
	if r.held {
		return r.remaining, true, true
	}
	rem := r.deadline.Sub(e.d.Clock())
	if rem < 0 {
		rem = 0
	}
	return rem, false, true
}

func cloneTask(t model.Task) model.Task {
	t.Supplements = append([]model.Supplement(nil), t.Supplements...)
	t.Permissions = append([]model.PermissionRequest(nil), t.Permissions...)
	t.Handoff.Files = append([]model.FileRef(nil), t.Handoff.Files...)
	t.Handoff.Logs = append([]string(nil), t.Handoff.Logs...)
	t.Handoff.Artifacts = append([]model.ID(nil), t.Handoff.Artifacts...)
	t.Handoff.Images = append([]string(nil), t.Handoff.Images...)
	return t
}

func isTerminal(s model.TaskState) bool {
	return s == model.TaskDone || s == model.TaskFailed || s == model.TaskCancelled
}

// Wait blocks until the task reaches done, failed or cancelled.
func (e *Engine) Wait(ctx context.Context, id model.ID) (model.Task, error) {
	for {
		e.mu.Lock()
		r, ok := e.recs[id]
		if !ok {
			e.mu.Unlock()
			return model.Task{}, fmt.Errorf("tasks: unknown task %s", id)
		}
		if isTerminal(r.Task.State) {
			t := cloneTask(r.Task)
			e.mu.Unlock()
			return t, nil
		}
		ch := e.chg
		e.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return model.Task{}, ctx.Err()
		}
	}
}

// ---------------------------------------------------------------- propose

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func deriveTitle(goal string) string {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(goal), "\n", 2)[0])
	r := []rune(line)
	if len(r) > 60 {
		r = r[:60]
	}
	return string(r)
}

func validAgent(a model.AgentID) bool {
	for _, x := range model.AllAgents {
		if x == a {
			return true
		}
	}
	return false
}

// Propose creates a proposed task. AutoSendS: >0 counts down that many
// seconds; 0 uses Config.DefaultAutoSendS; <0 waits for the user.
func (e *Engine) Propose(ctx context.Context, from model.ID, p extapi.Proposal) (model.Task, error) {
	goal := strings.TrimSpace(p.Goal)
	if goal == "" {
		return model.Task{}, errors.New("tasks: proposal needs a goal")
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = deriveTitle(goal)
	}
	if p.Mode != "" && p.Mode != model.ModeInteractive && p.Mode != model.ModeHeadless {
		return model.Task{}, fmt.Errorf("tasks: unknown mode %q", p.Mode)
	}
	if p.Agent != "" && !validAgent(p.Agent) {
		return model.Task{}, fmt.Errorf("tasks: unknown agent %q", p.Agent)
	}

	var sess model.Session
	if from != "" && e.d.Sessions != nil {
		sess, _ = e.d.Sessions.Get(from)
	}
	depth := 1
	var parent model.ID
	if sess.Task != "" {
		e.mu.Lock()
		if pr, ok := e.recs[sess.Task]; ok {
			depth = pr.Task.Depth + 1
			parent = pr.Task.ID
		}
		e.mu.Unlock()
	}
	if depth > e.d.Config.MaxDepth {
		return model.Task{}, fmt.Errorf("tasks: delegation depth limit %d reached", e.d.Config.MaxDepth)
	}

	projID := p.Project
	if projID == "" {
		projID = sess.Project
	}
	if projID == "" {
		return model.Task{}, errors.New("tasks: no project (proposer session unknown and none given)")
	}
	proj, ok := e.d.Projects.Get(projID)
	if !ok {
		return model.Task{}, fmt.Errorf("tasks: unknown project %s", projID)
	}
	folder, err := resolveFolder(proj, p.Folder, sess, projID)
	if err != nil {
		return model.Task{}, err
	}

	agent := p.Agent
	if agent == "" {
		agent = sess.Agent
	}
	if agent == "" {
		agent = model.AgentClaude
	}
	mode := p.Mode
	if mode == "" {
		mode = model.ModeInteractive
	}
	auto := p.AutoSendS
	if auto == 0 {
		auto = e.d.Config.DefaultAutoSendS
	}
	if auto < 0 {
		auto = 0
	}

	now := e.d.Clock()
	t := model.Task{
		ID: model.NewID("t"), Parent: parent, Depth: depth, Title: title, Goal: goal, DoneWhen: strings.TrimSpace(p.DoneWhen),
		Agent: agent, Model: p.Model, Mode: mode, Project: projID, Folder: folder, Dir: folder,
		State: model.TaskProposed, Handoff: p.Handoff, ProposedBy: from, Created: now, Updated: now,
	}
	rec := &record{Task: cloneTask(t), Meta: meta{Isolate: p.Isolate, AutoSendS: auto, Hint: strings.TrimSpace(p.BranchHint)}, stop: make(chan struct{})}
	if auto > 0 {
		rec.deadline = now.Add(time.Duration(auto) * time.Second)
	}
	e.mu.Lock()
	e.recs[t.ID] = rec
	e.order = append(e.order, t.ID)
	e.touch(rec)
	out := cloneTask(rec.Task)
	e.mu.Unlock()
	if auto > 0 {
		go e.countdown(t.ID, rec.stop)
	}
	return out, nil
}

func resolveFolder(proj model.Project, want string, sess model.Session, projID model.ID) (string, error) {
	if want == "" && sess.Project == projID {
		want = sess.Folder
	}
	if want == "" {
		if len(proj.Folders) == 0 {
			return "", fmt.Errorf("tasks: project %s has no folders", proj.ID)
		}
		return proj.Folders[0].Path, nil
	}
	for _, f := range proj.Folders {
		if samePath(f.Path, want) {
			return f.Path, nil
		}
	}
	return "", fmt.Errorf("tasks: folder %q is not part of project %s", want, proj.ID)
}

func (e *Engine) countdown(id model.ID, stop chan struct{}) {
	tk := time.NewTicker(e.d.Config.Tick)
	defer tk.Stop()
	for {
		select {
		case <-stop:
			return
		case <-e.ctx.Done():
			return
		case <-tk.C:
		}
		e.mu.Lock()
		r, ok := e.recs[id]
		if !ok || r.Task.State != model.TaskProposed {
			e.mu.Unlock()
			return
		}
		fire := !r.held && !r.deadline.IsZero() && !e.d.Clock().Before(r.deadline)
		e.mu.Unlock()
		if fire {
			_, _ = e.Confirm(e.ctx, id, nil)
			return
		}
	}
}

// Hold pauses the countdown (the user started editing the card).
func (e *Engine) Hold(id model.ID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.recs[id]
	if !ok || r.Task.State != model.TaskProposed {
		return fmt.Errorf("tasks: %s is not a proposed task", id)
	}
	if r.held {
		return nil
	}
	r.held = true
	if !r.deadline.IsZero() {
		r.remaining = r.deadline.Sub(e.d.Clock())
		if r.remaining < 0 {
			r.remaining = 0
		}
	}
	e.publishLocked(r.Task)
	return nil
}

// Release resumes a held countdown with the remaining time.
func (e *Engine) Release(id model.ID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.recs[id]
	if !ok || r.Task.State != model.TaskProposed {
		return fmt.Errorf("tasks: %s is not a proposed task", id)
	}
	if !r.held {
		return nil
	}
	r.held = false
	if !r.deadline.IsZero() {
		r.deadline = e.d.Clock().Add(r.remaining)
	}
	e.publishLocked(r.Task)
	return nil
}

// Cancel cancels a proposed or live task (headless processes are killed).
func (e *Engine) Cancel(id model.ID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.recs[id]
	if !ok {
		return fmt.Errorf("tasks: unknown task %s", id)
	}
	if isTerminal(r.Task.State) {
		return fmt.Errorf("tasks: %s already %s", id, r.Task.State)
	}
	r.cancelled = true
	r.Task.State = model.TaskCancelled
	if r.stop != nil {
		close(r.stop)
		r.stop = nil
	}
	if r.proc != nil {
		_ = r.proc.Kill()
	}
	e.touch(r)
	return nil
}

// ---------------------------------------------------------------- confirm / start

// Confirm applies the user's edits to a proposed task and starts it.
// Non-empty edit fields override; Isolate and Handoff.Notes/Images always
// replace when edit is non-nil.
func (e *Engine) Confirm(ctx context.Context, id model.ID, edit *extapi.Proposal) (model.Task, error) {
	e.mu.Lock()
	r, ok := e.recs[id]
	if !ok {
		e.mu.Unlock()
		return model.Task{}, fmt.Errorf("tasks: unknown task %s", id)
	}
	if r.Task.State != model.TaskProposed {
		e.mu.Unlock()
		return model.Task{}, fmt.Errorf("tasks: %s is %s, not proposed", id, r.Task.State)
	}
	if edit != nil {
		if err := e.applyEditLocked(r, edit); err != nil {
			e.mu.Unlock()
			return model.Task{}, err
		}
	}
	r.Task.State = model.TaskQueued
	if r.stop != nil {
		close(r.stop)
		r.stop = nil
	}
	e.touch(r)
	e.mu.Unlock()
	return e.start(ctx, id)
}

func (e *Engine) applyEditLocked(r *record, ed *extapi.Proposal) error {
	t := &r.Task
	if ed.Mode != "" && ed.Mode != model.ModeInteractive && ed.Mode != model.ModeHeadless {
		return fmt.Errorf("tasks: unknown mode %q", ed.Mode)
	}
	if ed.Agent != "" && !validAgent(ed.Agent) {
		return fmt.Errorf("tasks: unknown agent %q", ed.Agent)
	}
	if ed.Project != "" && ed.Project != t.Project || ed.Folder != "" {
		pid := t.Project
		if ed.Project != "" {
			pid = ed.Project
		}
		proj, ok := e.d.Projects.Get(pid)
		if !ok {
			return fmt.Errorf("tasks: unknown project %s", pid)
		}
		folder := ed.Folder
		if folder == "" && pid == t.Project {
			folder = t.Folder
		}
		f, err := resolveFolder(proj, folder, model.Session{}, pid)
		if err != nil {
			return err
		}
		t.Project, t.Folder, t.Dir = pid, f, f
	}
	if s := strings.TrimSpace(ed.Title); s != "" {
		t.Title = s
	}
	if s := strings.TrimSpace(ed.Goal); s != "" {
		t.Goal = s
	}
	if s := strings.TrimSpace(ed.DoneWhen); s != "" {
		t.DoneWhen = s
	}
	if ed.Agent != "" {
		t.Agent = ed.Agent
	}
	if ed.Model != "" {
		t.Model = ed.Model
	}
	if ed.Mode != "" {
		t.Mode = ed.Mode
	}
	r.Meta.Isolate = ed.Isolate
	if s := strings.TrimSpace(ed.BranchHint); s != "" {
		r.Meta.Hint = s
	}
	t.Handoff.Notes = ed.Handoff.Notes
	if ed.Handoff.Images != nil {
		t.Handoff.Images = append([]string(nil), ed.Handoff.Images...)
	}
	return nil
}

func (e *Engine) fail(id model.ID, err error) (model.Task, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id]
	if r.Task.State != model.TaskCancelled {
		r.Task.State = model.TaskFailed
		if r.Task.Result != "" {
			r.Task.Result += "\n"
		}
		r.Task.Result += "error: " + err.Error()
		e.touch(r)
	}
	return cloneTask(r.Task), err
}

func (e *Engine) start(ctx context.Context, id model.ID) (model.Task, error) {
	e.mu.Lock()
	r := e.recs[id]
	t := cloneTask(r.Task)
	isolate := r.Meta.Isolate
	hint := r.Meta.Hint
	e.mu.Unlock()

	if isolate {
		if e.d.Worktrees == nil {
			return e.fail(id, errors.New("no worktree service"))
		}
		info, err := e.d.Worktrees.Create(ctx, core.WorktreeCreate{Repo: t.Folder, Title: t.Title, Hint: hint})
		if err != nil {
			return e.fail(id, fmt.Errorf("create worktree: %w", err))
		}
		e.mu.Lock()
		r.Task.Worktree, r.Task.Dir, r.Meta.Branch = info.Name, info.Path, info.Branch
		t = cloneTask(r.Task)
		e.mu.Unlock()
	}

	e.mu.Lock()
	if r.Task.State == model.TaskCancelled {
		out := cloneTask(r.Task)
		e.mu.Unlock()
		return out, errors.New("tasks: cancelled")
	}
	prompt := RenderHandoff(withPending(t))
	branch := r.Meta.Branch
	e.mu.Unlock()

	if t.Mode == model.ModeHeadless {
		if err := e.launchHeadless(id, prompt, t.Handoff.Images, ""); err != nil {
			return e.fail(id, err)
		}
		e.mu.Lock()
		e.markAllSentLocked(r)
		r.Task.State = model.TaskRunning
		e.touch(r)
		out := cloneTask(r.Task)
		e.mu.Unlock()
		return out, nil
	}

	if e.d.Sessions == nil {
		return e.fail(id, errors.New("no session service"))
	}
	sess, err := e.d.Sessions.Open(ctx, core.OpenRequest{
		Project: t.Project, Folder: t.Folder, Agent: t.Agent, Model: t.Model, Title: t.Title,
		Dir: t.Dir, Worktree: t.Worktree, Branch: branch, Task: t.ID, Prompt: prompt, Images: t.Handoff.Images,
	})
	if err != nil {
		return e.fail(id, fmt.Errorf("open session: %w", err))
	}
	e.mu.Lock()
	r.Task.Session = sess.ID
	e.markAllSentLocked(r)
	if r.Task.State != model.TaskCancelled {
		r.Task.State = model.TaskRunning
	}
	e.touch(r)
	out := cloneTask(r.Task)
	e.mu.Unlock()
	return out, nil
}

func (e *Engine) markAllSentLocked(r *record) {
	for i := range r.Task.Supplements {
		r.Task.Supplements[i].Sent = true
	}
}

// withPending returns t with only unsent supplements (rendered into the handoff).
func withPending(t model.Task) model.Task {
	var p []model.Supplement
	for _, s := range t.Supplements {
		if !s.Sent {
			p = append(p, s)
		}
	}
	t.Supplements = p
	return t
}

// launchHeadless starts (or resumes) a headless run and watches it.
func (e *Engine) launchHeadless(id model.ID, prompt string, images []string, resume string) error {
	if e.d.Agents == nil || e.d.Runner == nil {
		return errors.New("no agents/runner service")
	}
	e.mu.Lock()
	r := e.recs[id]
	t := cloneTask(r.Task)
	e.mu.Unlock()

	var extra []string
	if proj, ok := e.d.Projects.Get(t.Project); ok {
		for _, f := range proj.Folders {
			if !samePath(f.Path, t.Folder) {
				extra = append(extra, f.Path)
			}
		}
	}
	proto := ""
	if t.Agent.UsesACP() {
		proto = "acp" // agy/opencode/grok headless tasks run over ACP; the Runner must understand plan.Protocol
	}
	plan, err := e.d.Agents.Launch(e.ctx, core.LaunchRequest{
		Agent: t.Agent, Model: t.Model, Dir: t.Dir, ExtraDirs: extra, Session: id, Prompt: prompt,
		Images: images, Resume: resume, Interactive: false, RelayExe: e.d.RelayExe, Task: id, Depth: t.Depth,
		Protocol: proto,
	})
	if err != nil {
		return fmt.Errorf("launch: %w", err)
	}
	var proc Process
	proc, err = e.d.Runner.Start(e.ctx, plan, func(u Update) { e.onUpdate(id, u) })
	if err != nil {
		if plan.Cleanup != nil {
			plan.Cleanup()
		}
		return fmt.Errorf("run: %w", err)
	}
	e.mu.Lock()
	r.proc = proc
	e.mu.Unlock()
	go func() {
		res := proc.Wait()
		if plan.Cleanup != nil {
			plan.Cleanup()
		}
		e.onExit(id, proc, res)
	}()
	return nil
}

func (e *Engine) onUpdate(id model.ID, u Update) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.recs[id]
	if !ok {
		return
	}
	if u.AgentRef != "" && r.Meta.AgentRef != u.AgentRef {
		r.Meta.AgentRef = u.AgentRef
		e.save(r)
	}
	if u.Permission != nil && !isTerminal(r.Task.State) {
		r.Task.Permissions = append(r.Task.Permissions, *u.Permission)
		r.Task.State = model.TaskBlocked
		e.touch(r)
		e.notifyLocked(r.Task, "任務「"+r.Task.Title+"」需要權限:"+u.Permission.Title)
	}
	if u.PermissionDone != "" {
		kept := r.Task.Permissions[:0:0]
		for _, p := range r.Task.Permissions {
			if p.ID != u.PermissionDone {
				kept = append(kept, p)
			}
		}
		if len(kept) != len(r.Task.Permissions) {
			r.Task.Permissions = kept
			if len(kept) == 0 && r.Task.State == model.TaskBlocked {
				r.Task.State = model.TaskRunning
			}
			e.touch(r)
		}
	}
}

func (e *Engine) notifyLocked(t model.Task, text string) {
	if e.d.Bus == nil {
		return
	}
	b, _ := json.Marshal(model.Notification{Level: "warn", Text: text, Ref: t.ID})
	e.d.Bus.Publish(model.Event{Kind: model.EvNotify, Time: e.d.Clock(), Session: t.Session, Task: t.ID, Source: "core", Data: b})
}

// Respond sends the user's choice for a pending permission request of a
// headless task back to the agent. An empty optionID declines (cancels) it.
func (e *Engine) Respond(id, requestID model.ID, optionID string) error {
	e.mu.Lock()
	r, ok := e.recs[id]
	var proc Process
	pending := false
	if ok {
		proc = r.proc
		for _, p := range r.Task.Permissions {
			pending = pending || p.ID == requestID
		}
	}
	e.mu.Unlock()
	if !ok {
		return errors.New("tasks: unknown task " + string(id))
	}
	rp, can := proc.(Responder)
	if !pending || !can {
		return errors.New("tasks: no pending permission request " + string(requestID))
	}
	return rp.Respond(string(requestID), optionID)
}

func (e *Engine) onExit(id model.ID, proc Process, res Result) {
	e.mu.Lock()
	r, ok := e.recs[id]
	if !ok || r.proc != proc {
		e.mu.Unlock()
		return
	}
	r.proc = nil
	if res.AgentRef != "" {
		r.Meta.AgentRef = res.AgentRef
	}
	if r.cancelled || r.Task.State == model.TaskCancelled {
		e.mu.Unlock()
		return
	}
	pending := hasUnsent(r.Task)
	if pending && r.Meta.AgentRef != "" && (r.interrupted || res.Err == nil) {
		r.interrupted = false
		e.mu.Unlock()
		if err := e.resume(id); err != nil {
			_, _ = e.fail(id, err)
		}
		return
	}
	r.interrupted = false
	r.Task.Permissions = nil
	if res.Text != "" {
		r.Task.Result = res.Text
	}
	if res.Err != nil {
		r.Task.State = model.TaskFailed
		if r.Task.Result != "" {
			r.Task.Result += "\n"
		}
		r.Task.Result += "error: " + res.Err.Error()
	} else {
		r.Task.State = model.TaskDone
	}
	e.touch(r)
	e.mu.Unlock()
}

func hasUnsent(t model.Task) bool {
	for _, s := range t.Supplements {
		if !s.Sent {
			return true
		}
	}
	return false
}

// resume sends all unsent supplements to the CLI's resume of this task.
func (e *Engine) resume(id model.ID) error {
	e.mu.Lock()
	r := e.recs[id]
	ref := r.Meta.AgentRef
	var texts, images, ids []string
	for _, s := range r.Task.Supplements {
		if !s.Sent {
			texts = append(texts, s.Text)
			images = append(images, s.Images...)
			ids = append(ids, string(s.ID))
		}
	}
	r.Task.State = model.TaskRunning
	e.touch(r)
	e.mu.Unlock()
	if ref == "" {
		return errors.New("no agent session id to resume")
	}
	if err := e.launchHeadless(id, strings.Join(texts, "\n\n"), images, ref); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range r.Task.Supplements {
		for _, sid := range ids {
			if string(r.Task.Supplements[i].ID) == sid {
				r.Task.Supplements[i].Sent = true
			}
		}
	}
	e.touch(r)
	return nil
}

// ---------------------------------------------------------------- supplement

func supplementText(s model.Supplement) string {
	var b strings.Builder
	b.WriteString(s.Text)
	for _, im := range s.Images {
		b.WriteString("\n[image: " + im + "]")
	}
	return b.String()
}

// Supplement adds an instruction to a task. Interactive: typed into the tab
// (queued until idle unless Interrupt). Headless: queued until the current run
// finishes, then delivered via the CLI's resume; Interrupt kills and resumes now.
func (e *Engine) Supplement(id model.ID, s model.Supplement) error {
	if strings.TrimSpace(s.Text) == "" && len(s.Images) == 0 {
		return errors.New("tasks: empty supplement")
	}
	if s.ID == "" {
		s.ID = model.NewID("s")
	}
	s.Sent = false
	if s.Created.IsZero() {
		s.Created = e.d.Clock()
	}
	e.mu.Lock()
	r, ok := e.recs[id]
	if !ok {
		e.mu.Unlock()
		return fmt.Errorf("tasks: unknown task %s", id)
	}
	st := r.Task.State
	if st == model.TaskCancelled {
		e.mu.Unlock()
		return fmt.Errorf("tasks: %s is cancelled", id)
	}
	if st == model.TaskFailed && (r.Task.Mode != model.ModeHeadless || r.Meta.AgentRef == "") {
		e.mu.Unlock()
		return fmt.Errorf("tasks: %s failed and cannot be resumed", id)
	}
	r.Task.Supplements = append(r.Task.Supplements, s)
	e.touch(r)

	if r.Task.Mode == model.ModeInteractive {
		sess := r.Task.Session
		e.mu.Unlock()
		if sess == "" || (st != model.TaskRunning && st != model.TaskBlocked) {
			return nil // delivered when the tab opens (part of the handoff or flushed)
		}
		if err := e.d.Sessions.Send(sess, supplementText(s), !s.Interrupt); err != nil {
			return err
		}
		e.markSent(id, s.ID)
		return nil
	}

	// headless
	switch {
	case r.proc != nil:
		if s.Interrupt {
			r.interrupted = true
			_ = r.proc.Kill()
		}
		e.mu.Unlock()
		return nil
	case st == model.TaskDone || st == model.TaskFailed:
		ref := r.Meta.AgentRef
		e.mu.Unlock()
		if ref == "" {
			return errors.New("tasks: no agent session id to resume")
		}
		return e.resume(id)
	default: // proposed / queued / launching: delivered with the start or at exit
		e.mu.Unlock()
		return nil
	}
}

func (e *Engine) markSent(id, sid model.ID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id]
	for i := range r.Task.Supplements {
		if r.Task.Supplements[i].ID == sid {
			r.Task.Supplements[i].Sent = true
		}
	}
	e.touch(r)
}

// ---------------------------------------------------------------- update

// Update applies state reported by sessions or hooks: State, Result (when
// non-empty) and Session (when non-empty). Terminal tasks stay terminal.
func (e *Engine) Update(t model.Task) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.recs[t.ID]
	if !ok {
		return fmt.Errorf("tasks: unknown task %s", t.ID)
	}
	if isTerminal(r.Task.State) {
		return nil
	}
	if t.State != "" {
		r.Task.State = t.State
	}
	if t.Result != "" {
		r.Task.Result = t.Result
	}
	if t.Session != "" {
		r.Task.Session = t.Session
	}
	e.touch(r)
	return nil
}
