package app

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/procattr"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Minimal in-package implementations used when a Deps field is nil, so the
// GUI works before the owning packages land.

var errUnsupported = errors.New("app: not available yet")

var agentNames = map[model.AgentID]string{
	model.AgentClaude: "Claude Code", model.AgentCodex: "Codex", model.AgentOpenCode: "OpenCode",
	model.AgentGrok: "Grok", model.AgentAgy: "Antigravity",
}

var agentExes = map[model.AgentID]string{
	model.AgentClaude: "claude", model.AgentCodex: "codex", model.AgentOpenCode: "opencode",
	model.AgentGrok: "grok", model.AgentAgy: "agy",
}

// ---- agents

type fallbackAgents struct{}

func (fallbackAgents) List(ctx context.Context) ([]extapi.AgentInfo, error) {
	var out []extapi.AgentInfo
	for _, id := range model.AllAgents {
		_, err := exec.LookPath(agentExes[id])
		out = append(out, extapi.AgentInfo{ID: id, Name: agentNames[id], Installed: err == nil, LoggedIn: "unknown"})
	}
	return out, nil
}

func (fallbackAgents) Complete(ctx context.Context, req extapi.CompleteRequest) (extapi.CompleteResponse, error) {
	return extapi.CompleteResponse{}, errUnsupported
}

func (fallbackAgents) Launch(ctx context.Context, req core.LaunchRequest) (core.LaunchPlan, error) {
	exe, ok := agentExes[req.Agent]
	if !ok {
		return core.LaunchPlan{}, fmt.Errorf("unknown agent %q", req.Agent)
	}
	argv := []string{exe}
	if req.Prompt != "" {
		argv = append(argv, req.Prompt)
	}
	return core.LaunchPlan{Argv: argv, Dir: req.Dir}, nil
}

func (fallbackAgents) Models(ctx context.Context, id model.AgentID) ([]string, error) {
	return nil, nil
}

func (fallbackAgents) LoginArgv(id model.AgentID) []string {
	if exe, ok := agentExes[id]; ok {
		return []string{exe, "login"}
	}
	return nil
}

// ---- worktrees (git CLI, Create/Remove only)

type fallbackWorktrees struct{}

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r > 127:
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "task"
	}
	return out
}

func (fallbackWorktrees) Create(ctx context.Context, o core.WorktreeCreate) (core.WorktreeInfo, error) {
	name := o.Name
	if name == "" {
		name = slug(o.Title)
	}
	branch := o.Branch
	if branch == "" {
		branch = "task/" + name
	}
	dir := filepath.Join(paths.Worktrees(filepath.Base(o.Repo)), name)
	args := []string{"-C", o.Repo, "worktree", "add", "-b", branch, dir}
	if o.Base != "" {
		args = append(args, o.Base)
	}
	if out, err := procattr.Hide(exec.CommandContext(ctx, "git", args...)).CombinedOutput(); err != nil {
		return core.WorktreeInfo{}, fmt.Errorf("git worktree add: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return core.WorktreeInfo{Repo: o.Repo, Name: name, Branch: branch, Path: dir, Base: o.Base}, nil
}
func (fallbackWorktrees) List(context.Context, string) ([]core.WorktreeInfo, error) { return nil, nil }
func (fallbackWorktrees) Status(_ context.Context, w core.WorktreeInfo) (core.WorktreeInfo, error) {
	return w, nil
}
func (fallbackWorktrees) Diff(context.Context, core.WorktreeInfo) (string, error) { return "", nil }
func (fallbackWorktrees) Precheck(context.Context, core.WorktreeInfo) ([]string, error) {
	return nil, nil
}
func (fallbackWorktrees) Land(context.Context, core.WorktreeInfo, core.LandOptions) error {
	return errUnsupported
}
func (fallbackWorktrees) Remove(ctx context.Context, w core.WorktreeInfo, force bool) error {
	args := []string{"-C", w.Repo, "worktree", "remove", w.Path}
	if force {
		args = append(args, "--force")
	}
	return procattr.Hide(exec.CommandContext(ctx, "git", args...)).Run()
}

// ---- output

type memOutput struct {
	mu    sync.Mutex
	items map[model.ID][]model.OutputItem
}

func newMemOutput() *memOutput { return &memOutput{items: map[model.ID][]model.OutputItem{}} }

func (o *memOutput) Append(it model.OutputItem) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if it.ID == "" {
		it.ID = model.NewID("o")
	}
	if it.Time.IsZero() {
		it.Time = time.Now()
	}
	o.items[it.Session] = append(o.items[it.Session], it)
}

func (o *memOutput) List(session model.ID, limit int) []model.OutputItem {
	o.mu.Lock()
	defer o.mu.Unlock()
	l := o.items[session]
	if limit > 0 && len(l) > limit {
		l = l[len(l)-limit:]
	}
	return append([]model.OutputItem(nil), l...)
}

func (o *memOutput) Ingest(model.ID, model.AgentID, string) error { return nil }

// ---- tasks

type memTasks struct {
	mu    sync.Mutex
	tasks map[model.ID]*model.Task
	order []model.ID
	wait  map[model.ID]chan struct{}
}

func newMemTasks() *memTasks {
	return &memTasks{tasks: map[model.ID]*model.Task{}, wait: map[model.ID]chan struct{}{}}
}

func (t *memTasks) Propose(ctx context.Context, from model.ID, p extapi.Proposal) (model.Task, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	task := &model.Task{
		ID: model.NewID("t"), Title: p.Title, Goal: p.Goal, DoneWhen: p.DoneWhen, Agent: p.Agent, Model: p.Model,
		Mode: p.Mode, Project: p.Project, Folder: p.Folder, State: model.TaskProposed, Handoff: p.Handoff,
		ProposedBy: from, Created: now, Updated: now,
	}
	if task.Mode == "" {
		task.Mode = model.ModeInteractive
	}
	t.tasks[task.ID] = task
	t.order = append(t.order, task.ID)
	t.wait[task.ID] = make(chan struct{})
	return *task, nil
}

func (t *memTasks) Get(id model.ID) (model.Task, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if x, ok := t.tasks[id]; ok {
		return *x, true
	}
	return model.Task{}, false
}

func (t *memTasks) List() []model.Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]model.Task, 0, len(t.order))
	for _, id := range t.order {
		out = append(out, *t.tasks[id])
	}
	return out
}

func finished(s model.TaskState) bool {
	return s == model.TaskDone || s == model.TaskFailed || s == model.TaskCancelled
}

func (t *memTasks) Wait(ctx context.Context, id model.ID) (model.Task, error) {
	t.mu.Lock()
	ch := t.wait[id]
	t.mu.Unlock()
	if ch == nil {
		return model.Task{}, errors.New("unknown task")
	}
	select {
	case <-ch:
	case <-ctx.Done():
		return model.Task{}, ctx.Err()
	}
	x, _ := t.Get(id)
	return x, nil
}

func (t *memTasks) Supplement(id model.ID, s model.Supplement) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	x, ok := t.tasks[id]
	if !ok {
		return errors.New("unknown task")
	}
	if s.ID == "" {
		s.ID = model.NewID("u")
	}
	s.Created = time.Now()
	x.Supplements = append(x.Supplements, s)
	x.Updated = s.Created
	return nil
}

func (t *memTasks) Confirm(ctx context.Context, id model.ID, edit *extapi.Proposal) (model.Task, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	x, ok := t.tasks[id]
	if !ok {
		return model.Task{}, errors.New("unknown task")
	}
	if edit != nil {
		if edit.Title != "" {
			x.Title = edit.Title
		}
		if edit.Goal != "" {
			x.Goal = edit.Goal
		}
		if edit.Agent != "" {
			x.Agent = edit.Agent
		}
		if edit.Model != "" {
			x.Model = edit.Model
		}
	}
	x.State = model.TaskQueued
	x.Updated = time.Now()
	return *x, nil
}

func (t *memTasks) Hold(id model.ID) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.tasks[id]; !ok {
		return errors.New("unknown task")
	}
	return nil
}

func (t *memTasks) Cancel(id model.ID) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	x, ok := t.tasks[id]
	if !ok {
		return errors.New("unknown task")
	}
	x.State = model.TaskCancelled
	x.Updated = time.Now()
	t.close(id)
	return nil
}

func (t *memTasks) Update(task model.Task) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.tasks[task.ID]; !ok {
		return errors.New("unknown task")
	}
	task.Updated = time.Now()
	cp := task
	t.tasks[task.ID] = &cp
	if finished(task.State) {
		t.close(task.ID)
	}
	return nil
}

func (t *memTasks) close(id model.ID) {
	if ch, ok := t.wait[id]; ok {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
}

// ---- artifacts

type memArtifacts struct {
	mu    sync.Mutex
	items map[model.ID]*model.Artifact
	order []model.ID
	kinds []extapi.ArtifactKind
}

func newMemArtifacts() *memArtifacts { return &memArtifacts{items: map[model.ID]*model.Artifact{}} }

func (a *memArtifacts) Create(ctx context.Context, art model.Artifact) (model.Artifact, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if art.ID == "" {
		art.ID = model.NewID("a")
	}
	art.Created, art.Updated = now, now
	for i := range art.Versions {
		art.Versions[i].N = i + 1
		art.Versions[i].Created = now
	}
	cp := art
	a.items[art.ID] = &cp
	a.order = append(a.order, art.ID)
	return cp, nil
}

func (a *memArtifacts) Update(ctx context.Context, id model.ID, v model.ArtifactVersion) (model.Artifact, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	x, ok := a.items[id]
	if !ok {
		return model.Artifact{}, errors.New("unknown artifact")
	}
	v.N = len(x.Versions) + 1
	v.Created = time.Now()
	x.Versions = append(x.Versions, v)
	x.Updated = v.Created
	return *x, nil
}

func (a *memArtifacts) Get(id model.ID) (model.Artifact, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if x, ok := a.items[id]; ok {
		return *x, true
	}
	return model.Artifact{}, false
}

func (a *memArtifacts) List(session model.ID) []model.Artifact {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []model.Artifact
	for _, id := range a.order {
		x := a.items[id]
		if session == "" || x.Session == session {
			out = append(out, *x)
		}
	}
	return out
}

func (a *memArtifacts) AddComment(id model.ID, c model.Comment) (model.Artifact, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	x, ok := a.items[id]
	if !ok {
		return model.Artifact{}, errors.New("unknown artifact")
	}
	if c.ID == "" {
		c.ID = model.NewID("c")
	}
	c.Created = time.Now()
	x.Comments = append(x.Comments, c)
	return *x, nil
}

func (a *memArtifacts) MarkSent(id model.ID, ids []model.ID) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	x, ok := a.items[id]
	if !ok {
		return errors.New("unknown artifact")
	}
	for i := range x.Comments {
		for _, cid := range ids {
			if x.Comments[i].ID == cid {
				x.Comments[i].Sent = true
			}
		}
	}
	return nil
}

func (a *memArtifacts) Kinds() []extapi.ArtifactKind { return a.kinds }
func (a *memArtifacts) RegisterKind(k extapi.ArtifactKind) {
	a.mu.Lock()
	a.kinds = append(a.kinds, k)
	a.mu.Unlock()
}
