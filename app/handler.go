package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/patyhank/cc-engine/internal/hooks"
	"github.com/patyhank/cc-engine/internal/ipc"
	"github.com/patyhank/cc-engine/internal/mcp"
	"github.com/patyhank/cc-engine/internal/worktree"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Handler is the ipc.Handler the GUI serves to the relay processes: hooks
// become bus events (the session manager, the extension host and the output
// pane follow them), MCP tools route to tasks / artifacts / sessions /
// projects / extensions.
type Handler struct{ s *Services }

var _ ipc.Handler = (*Handler)(nil)

// NewHandler creates the IPC handler over the wired services.
func NewHandler(s *Services) *Handler { return &Handler{s: s} }

// Hook normalizes a hook payload and publishes it on the bus (the session
// manager derives the tab state, task state and transcript tailing from it,
// the extension host fans it out to the extensions). For claude's Stop hook it
// returns the root-cause extension's block decision when enforce mode wants
// one; the relay prints it on stdout.
func (h *Handler) Hook(ctx context.Context, req ipc.HookRequest) (json.RawMessage, error) {
	he := hooks.Normalize(req.Agent, req.Event, req.Payload)
	raw, _ := json.Marshal(he)
	sid := model.ID(req.Session)
	h.s.Bus.Publish(model.Event{Kind: model.EvHook, Session: sid, Source: "hook:" + req.Agent, Data: raw})
	if he.Name == hooks.Stop && he.Agent == model.AgentClaude && h.s.StopDecision != nil && sid != "" {
		if block, reason := h.s.StopDecision(sid); block {
			b, _ := json.Marshal(map[string]string{"decision": "block", "reason": reason})
			return b, nil
		}
	}
	return nil, nil
}

// MCPTools lists the tools offered to a session: the core tools plus the
// extensions' ("<ext>_<tool>").
func (h *Handler) MCPTools(ctx context.Context, session string) ([]ipc.Tool, error) {
	var out []ipc.Tool
	for _, t := range mcp.CoreTools() {
		out = append(out, ipc.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	if h.s.Extensions != nil {
		for _, t := range h.s.Extensions.Tools() {
			out = append(out, ipc.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
		}
	}
	return out, nil
}

func textResult(s string, isErr bool) ipc.CallResult {
	return ipc.CallResult{Content: []ipc.Content{{Type: "text", Text: s}}, IsError: isErr}
}

func jsonResult(v any) (ipc.CallResult, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ipc.CallResult{}, err
	}
	return textResult(string(b), false), nil
}

// MCPCall runs one tool for a session. Tool failures are error results, not
// transport errors.
func (h *Handler) MCPCall(ctx context.Context, req ipc.CallRequest) (ipc.CallResult, error) {
	from := model.ID(req.Session)
	var (
		res ipc.CallResult
		err error
	)
	switch req.Name {
	case "delegate":
		res, err = h.delegate(ctx, from, req.Arguments)
	case "task_report":
		res, err = h.taskReport(req.Arguments)
	case "task_get":
		res, err = h.taskGet(req.Arguments)
	case "task_wait":
		res, err = h.taskWait(ctx, req.Arguments)
	case "task_supplement":
		res, err = h.taskSupplement(req.Arguments)
	case "artifact_create":
		res, err = h.artifactCreate(ctx, from, req.Arguments)
	case "artifact_update":
		res, err = h.artifactUpdate(ctx, from, req.Arguments)
	case "artifact_get":
		res, err = h.artifactGet(req.Arguments)
	case "sessions_list":
		res, err = h.sessionsList(req.Arguments)
	case "projects_list":
		res, err = jsonResult(nonNil(h.s.Projects.List()))
	default:
		if h.s.Extensions == nil {
			return textResult("unknown tool "+req.Name, true), nil
		}
		r, cerr := h.s.Extensions.CallTool(ctx, from, req.Name, req.Arguments)
		if cerr != nil {
			return textResult(cerr.Error(), true), nil
		}
		return textResult(r.Text, r.IsError), nil
	}
	if err != nil {
		return textResult(err.Error(), true), nil
	}
	return res, nil
}

// caller is what the core knows about the session that called a tool. A
// headless task's session id is the task id.
type caller struct {
	session model.ID // GUI session, if any
	project model.ID
	folder  string
	task    model.ID
	agent   model.AgentID
}

func (h *Handler) caller(id model.ID) caller {
	c := caller{}
	if id == "" {
		return c
	}
	if s, ok := h.s.Sessions.Get(id); ok {
		return caller{session: s.ID, project: s.Project, folder: s.Folder, task: s.Task, agent: s.Agent}
	}
	if t, ok := h.s.Tasks.Get(id); ok {
		return caller{project: t.Project, folder: t.Folder, task: t.ID, agent: t.Agent}
	}
	return c
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}

func (h *Handler) delegate(ctx context.Context, from model.ID, args json.RawMessage) (ipc.CallResult, error) {
	a, err := decode[struct {
		extapi.Proposal
		Isolate *bool  `json:"isolate"` // the tool's default is true
		Summary string `json:"summary"` // compat: handoff.summary
		Notes   string `json:"notes"`
	}](args)
	if err != nil {
		return ipc.CallResult{}, err
	}
	p := a.Proposal
	p.Isolate = a.Isolate == nil || *a.Isolate
	if strings.TrimSpace(p.Title) == "" || strings.TrimSpace(p.Goal) == "" {
		return ipc.CallResult{}, errors.New("title and goal are required")
	}
	if p.Handoff.Summary == "" {
		p.Handoff.Summary = a.Summary
	}
	if p.Handoff.Notes == "" {
		p.Handoff.Notes = a.Notes
	}
	c := h.caller(from)
	if p.Project == "" {
		p.Project = c.project
	}
	if p.Folder == "" && p.Project == c.project {
		p.Folder = c.folder
	}
	t, err := h.s.Tasks.Propose(ctx, from, p)
	if err != nil {
		return ipc.CallResult{}, err
	}
	h.appendHandoff(c.session, t, p)
	return textResult(fmt.Sprintf("task %s proposed; the user sees a handoff card and can edit or cancel it. Continue your own work and use task_wait/task_get to collect the result.", t.ID), false), nil
}

// appendHandoff puts the handoff card into the proposer's output pane. The
// countdown itself belongs to the tasks engine; the card only displays it.
func (h *Handler) appendHandoff(session model.ID, t model.Task, p extapi.Proposal) {
	if session == "" || h.s.Output == nil {
		return
	}
	data := map[string]any{
		"problem": firstLine(t.Handoff.Summary, 160),
		"isolate": p.Isolate,
		"branch":  worktree.Slug(t.Title, p.BranchHint),
	}
	if cd, ok := h.s.Tasks.(Countdowner); ok {
		if rem, held, ok := cd.Countdown(t.ID); ok && !held {
			data["autoSendSeconds"] = int((rem + 500*time.Millisecond) / time.Second)
			data["deadline"] = time.Now().Add(rem).UTC().Format(time.RFC3339Nano)
		}
	}
	raw, _ := json.Marshal(data)
	h.s.Output.Append(model.OutputItem{
		ID: model.NewID("o"), Session: session, Kind: model.OutHandoff, Time: time.Now(),
		Text: t.Title, Ref: t.ID, Data: raw,
	})
}

type taskInfo struct {
	ID       model.ID        `json:"id"`
	Title    string          `json:"title"`
	State    model.TaskState `json:"state"`
	Mode     model.TaskMode  `json:"mode"`
	Agent    model.AgentID   `json:"agent"`
	Project  model.ID        `json:"project"`
	Folder   string          `json:"folder"`
	Dir      string          `json:"dir"`
	Worktree string          `json:"worktree,omitempty"`
	Session  model.ID        `json:"session,omitempty"`
	Result   string          `json:"result,omitempty"`
	Pending  int             `json:"unsentSupplements,omitempty"`
}

func infoOf(t model.Task) taskInfo {
	n := 0
	for _, s := range t.Supplements {
		if !s.Sent {
			n++
		}
	}
	return taskInfo{ID: t.ID, Title: t.Title, State: t.State, Mode: t.Mode, Agent: t.Agent, Project: t.Project,
		Folder: t.Folder, Dir: t.Dir, Worktree: t.Worktree, Session: t.Session, Result: t.Result, Pending: n}
}

func (h *Handler) task(id model.ID) (model.Task, error) {
	t, ok := h.s.Tasks.Get(id)
	if !ok {
		return model.Task{}, fmt.Errorf("unknown task %q", id)
	}
	return t, nil
}

func (h *Handler) taskGet(args json.RawMessage) (ipc.CallResult, error) {
	a, err := decode[idArgs](args)
	if err != nil {
		return ipc.CallResult{}, err
	}
	t, err := h.task(a.ID)
	if err != nil {
		return ipc.CallResult{}, err
	}
	return jsonResult(infoOf(t))
}

func (h *Handler) taskWait(ctx context.Context, args json.RawMessage) (ipc.CallResult, error) {
	a, err := decode[struct {
		ID      model.ID `json:"id"`
		Timeout int      `json:"timeoutSeconds"`
	}](args)
	if err != nil {
		return ipc.CallResult{}, err
	}
	if a.Timeout <= 0 {
		a.Timeout = 60
	}
	if a.Timeout > 600 {
		a.Timeout = 600
	}
	deadline := time.Now().Add(time.Duration(a.Timeout) * time.Second)
	for {
		t, err := h.task(a.ID)
		if err != nil {
			return ipc.CallResult{}, err
		}
		switch t.State {
		case model.TaskDone, model.TaskFailed, model.TaskCancelled, model.TaskBlocked:
			return jsonResult(infoOf(t))
		}
		if !time.Now().Before(deadline) {
			return jsonResult(infoOf(t)) // still running: the agent calls again
		}
		select {
		case <-ctx.Done():
			return ipc.CallResult{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (h *Handler) taskSupplement(args json.RawMessage) (ipc.CallResult, error) {
	a, err := decode[struct {
		ID        model.ID `json:"id"`
		Text      string   `json:"text"`
		Images    []string `json:"images"`
		Interrupt bool     `json:"interrupt"`
	}](args)
	if err != nil {
		return ipc.CallResult{}, err
	}
	if err := h.s.Tasks.Supplement(a.ID, model.Supplement{Text: a.Text, Images: a.Images, Interrupt: a.Interrupt}); err != nil {
		return ipc.CallResult{}, err
	}
	if a.Interrupt {
		return textResult("supplement sent", false), nil
	}
	return textResult("supplement queued; it is delivered when the task's agent is idle", false), nil
}

func (h *Handler) taskReport(args json.RawMessage) (ipc.CallResult, error) {
	a, err := decode[struct {
		ID      model.ID `json:"id"`
		Summary string   `json:"summary"`
		Status  string   `json:"status"`
	}](args)
	if err != nil {
		return ipc.CallResult{}, err
	}
	if strings.TrimSpace(a.Summary) == "" {
		return ipc.CallResult{}, errors.New("summary is required")
	}
	st := model.TaskDone
	switch a.Status {
	case "", "done":
	case "failed":
		st = model.TaskFailed
	case "blocked":
		st = model.TaskBlocked
	default:
		return ipc.CallResult{}, fmt.Errorf("unknown status %q", a.Status)
	}
	if _, err := h.task(a.ID); err != nil {
		return ipc.CallResult{}, err
	}
	if err := h.s.Tasks.Update(model.Task{ID: a.ID, State: st, Result: a.Summary}); err != nil {
		return ipc.CallResult{}, err
	}
	return textResult("reported: task "+string(a.ID)+" is "+string(st), false), nil
}

func (h *Handler) artifactCreate(ctx context.Context, from model.ID, args json.RawMessage) (ipc.CallResult, error) {
	a, err := decode[struct {
		Kind  model.ArtifactKind `json:"kind"`
		Title string             `json:"title"`
		Files map[string]string  `json:"files"`
	}](args)
	if err != nil {
		return ipc.CallResult{}, err
	}
	if len(a.Files) == 0 {
		return ipc.CallResult{}, errors.New("files is required")
	}
	c := h.caller(from)
	files := make(map[string][]byte, len(a.Files))
	for k, v := range a.Files {
		files[k] = []byte(v)
	}
	art, err := h.s.Artifacts.Create(ctx, model.Artifact{
		Kind: a.Kind, Title: a.Title, Project: c.project, Session: from, Task: c.task,
		Versions: []model.ArtifactVersion{{N: 1, Files: files, Author: authorOf(c.agent)}},
	})
	if err != nil {
		return ipc.CallResult{}, err
	}
	if c.session != "" && h.s.Output != nil {
		h.s.Output.Append(model.OutputItem{ID: model.NewID("o"), Session: c.session, Kind: model.OutArtifact, Time: time.Now(), Text: art.Title, Ref: art.ID})
	}
	return textResult(fmt.Sprintf("artifact %s created (v1); it is shown in the side panel", art.ID), false), nil
}

func authorOf(a model.AgentID) string {
	if a == "" {
		return "agent"
	}
	return string(a)
}

func (h *Handler) artifactUpdate(ctx context.Context, from model.ID, args json.RawMessage) (ipc.CallResult, error) {
	a, err := decode[struct {
		ID    model.ID          `json:"id"`
		Note  string            `json:"note"`
		Files map[string]string `json:"files"`
	}](args)
	if err != nil {
		return ipc.CallResult{}, err
	}
	if len(a.Files) == 0 {
		return ipc.CallResult{}, errors.New("files is required")
	}
	cur, ok := h.s.Artifacts.Get(a.ID)
	if !ok {
		return ipc.CallResult{}, fmt.Errorf("unknown artifact %q", a.ID)
	}
	files := map[string][]byte{}
	if v := cur.Latest(); v != nil {
		for k, b := range v.Files {
			files[k] = b
		}
	}
	for k, v := range a.Files {
		files[k] = []byte(v)
	}
	art, err := h.s.Artifacts.Update(ctx, a.ID, model.ArtifactVersion{Files: files, Author: authorOf(h.caller(from).agent), Note: a.Note})
	if err != nil {
		return ipc.CallResult{}, err
	}
	return textResult(fmt.Sprintf("artifact %s updated to v%d", art.ID, len(art.Versions)), false), nil
}

func (h *Handler) artifactGet(args json.RawMessage) (ipc.CallResult, error) {
	a, err := decode[struct {
		ID      model.ID `json:"id"`
		Version int      `json:"version"`
	}](args)
	if err != nil {
		return ipc.CallResult{}, err
	}
	art, ok := h.s.Artifacts.Get(a.ID)
	if !ok {
		return ipc.CallResult{}, fmt.Errorf("unknown artifact %q", a.ID)
	}
	v := art.Latest()
	if a.Version > 0 {
		v = nil
		for i := range art.Versions {
			if art.Versions[i].N == a.Version {
				v = &art.Versions[i]
			}
		}
	}
	if v == nil {
		return ipc.CallResult{}, errors.New("no such version")
	}
	files := map[string]string{}
	for k, b := range v.Files {
		if utf8.Valid(b) {
			files[k] = string(b)
		} else {
			files[k] = fmt.Sprintf("(binary, %d bytes)", len(b))
		}
	}
	type comment struct {
		ID     model.ID `json:"id"`
		Anchor string   `json:"anchor,omitempty"`
		Text   string   `json:"text"`
		Images []string `json:"images,omitempty"`
	}
	var cs []comment
	for _, c := range art.Comments {
		if !c.Sent {
			cs = append(cs, comment{c.ID, c.Anchor, c.Text, c.Images})
		}
	}
	return jsonResult(map[string]any{"id": art.ID, "kind": art.Kind, "title": art.Title, "version": v.N, "files": files, "unsentComments": nonNil(cs)})
}

func (h *Handler) sessionsList(args json.RawMessage) (ipc.CallResult, error) {
	a, err := decode[struct {
		Project model.ID `json:"project"`
	}](args)
	if err != nil {
		return ipc.CallResult{}, err
	}
	var out []model.Session
	for _, s := range h.s.Sessions.List() {
		if a.Project == "" || s.Project == a.Project {
			out = append(out, s)
		}
	}
	return jsonResult(nonNil(out))
}
