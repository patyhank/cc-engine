package app

// ACP integration (agy, opencode, grok run entirely over the Agent Client
// Protocol; see internal/acp). This file is self-contained so it does not
// collide with gui.go / bindings.go / sessions.go edits. To switch it on, the
// app owner adds these lines:
//
//  1. bindings.go, at the end of (*Bindings).build():
//
//         registerACPBindings(b, t)
//
//     This serves acp.prompt{session,text,images,files,interrupt},
//     acp.cancel{session}, acp.permission{session,requestId,optionId},
//     acp.state{session}, acp.complete{session,kind:"file"|"command",query},
//     plus acp.mode{session,modeId}, acp.model{session,modelId} and
//     acp.config{session,id,value}.
//
//  2. sessions.go, first line of (*Manager).Open():
//
//         if req.Agent.UsesACP() { return m.OpenACP(ctx, req) }
//
//     and first line of (*Manager).Send() / (*Manager).Close():
//
//         if ok, err := m.SendACP(id, text, queue); ok { return err }
//         m.CloseACP(id) // then continue: it only stops the host
//
//  3. gui.go, where a tab's view is chosen: for a session whose
//     Agent.UsesACP() show a WebView at "acp.html?session=<id>" (full tab: the
//     conversation plus cc-engine's own input box) instead of the PTY
//     terminal + output.html split. Claude Code and Codex keep their native
//     TUI. The page needs no other wiring: it reads output.list /
//     sessions.list / acp.state and listens to "cce.event" (output.item, acp,
//     usage, session.state).
//
//  4. wire.go already routes headless tasks of these agents through
//     acp.Runner (plan.Protocol "acp").

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/acp"
	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

// acpHost holds the ACP sessions of one Manager.
type acpHost struct {
	mu    sync.Mutex
	sess  map[model.ID]*acp.Session
	files map[model.ID]fileCache
}

var acpHosts sync.Map // *Manager -> *acpHost

func acpHostFor(m *Manager) *acpHost {
	if h, ok := acpHosts.Load(m); ok {
		return h.(*acpHost)
	}
	h, _ := acpHosts.LoadOrStore(m, &acpHost{sess: map[model.ID]*acp.Session{}, files: map[model.ID]fileCache{}})
	return h.(*acpHost)
}

// ACPSession returns the ACP host of a session (nil for native sessions).
func (m *Manager) ACPSession(id model.ID) *acp.Session {
	h := acpHostFor(m)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sess[id]
}

// OpenACP opens a session tab for an agent that runs over ACP. It returns
// as soon as the tab exists; the agent is started in the background and its
// failures show up in the conversation.
func (m *Manager) OpenACP(ctx context.Context, req core.OpenRequest) (model.Session, error) {
	return m.openACP(ctx, req, "")
}

func (m *Manager) openACP(ctx context.Context, req core.OpenRequest, id model.ID) (model.Session, error) {
	if m.deps.Agents == nil {
		return model.Session{}, errors.New("app: no agents service")
	}
	if !req.Agent.UsesACP() {
		return model.Session{}, fmt.Errorf("app: %s does not run over ACP", req.Agent)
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
		Interactive: true, RelayExe: m.relayExe(), Task: req.Task, Project: req.Project, Protocol: "acp",
	}
	if req.Task != "" && m.deps.Tasks != nil {
		if t, ok := m.deps.Tasks.Get(req.Task); ok {
			lr.Depth = t.Depth
		}
	}
	plan, err := m.deps.Agents.Launch(ctx, lr)
	if err != nil {
		return model.Session{}, err
	}
	if plan.Protocol != "acp" || plan.ACP == nil || len(plan.Argv) == 0 {
		if plan.Cleanup != nil {
			plan.Cleanup()
		}
		return model.Session{}, errors.New("app: agent returned no ACP launch plan")
	}
	log.Printf("cc-engine: launch ACP %s %s (task %q): %s", req.Agent, id, req.Task, logArgv(plan.Argv))
	title := req.Title
	if title == "" {
		title = filepath.Base(dir)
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
	host := acp.NewSession(acp.Options{
		Session: id, Agent: req.Agent, Output: m.deps.Output, Bus: m.deps.Bus,
		OnState: func(st model.SessionState) { m.SetState(id, st) },
		OnExit:  func(code int) { m.exited(id, code) },
		OnAgentRef: func(ref string) {
			m.mu.Lock()
			if e, ok := m.entries[id]; ok {
				e.sess.AgentRef = ref
			}
			m.mu.Unlock()
			m.changed() // sessions.json keeps the id for the next launch
		},
		ReadRoots: []string{filepath.Dir(paths.Attachments("_"))},
	})
	h := acpHostFor(m)
	h.mu.Lock()
	h.sess[id] = host
	h.mu.Unlock()
	m.install(id, &entry{sess: sess, argv: logArgv(plan.Argv), started: m.now(), req: req})
	m.publish(model.EvSessionStarted, id, sess)
	m.changed()

	go func() {
		if err := host.Start(context.Background(), plan); err != nil {
			if errors.Is(err, context.Canceled) {
				return // the tab was closed while the agent was starting
			}
			log.Printf("cc-engine: ACP %s start failed: %v", id, err)
			if m.deps.Output != nil {
				m.deps.Output.Append(model.OutputItem{
					ID: model.NewID("o"), Session: id, Kind: model.OutNotice, Source: "error", Time: m.now(),
					Text: "無法啟動 " + string(req.Agent) + ":" + err.Error(),
				})
			}
			m.SetState(id, model.StateError)
			if plan.Cleanup != nil {
				plan.Cleanup()
			}
			return
		}
		// session/load needs the loadSession capability (and a still-known
		// id): otherwise the agent started a new conversation.
		if req.Resume != "" && host.AgentRef() != req.Resume {
			m.notify(id, "這個 Agent 無法接回上次的對話,已開新對話")
		}
	}()
	return sess, nil
}

// SendACP delivers text to an ACP session: queued behind the running turn
// when queue is set, otherwise interrupting it. handled is false for native
// sessions (use the PTY path).
func (m *Manager) SendACP(id model.ID, text string, queue bool) (handled bool, err error) {
	s := m.ACPSession(id)
	if s == nil {
		return false, nil
	}
	return true, s.Prompt(text, nil, nil, !queue)
}

// CloseACP stops the ACP host of a session (no-op for native sessions).
func (m *Manager) CloseACP(id model.ID) bool {
	h := acpHostFor(m)
	h.mu.Lock()
	s := h.sess[id]
	delete(h.sess, id)
	delete(h.files, id)
	h.mu.Unlock()
	if s == nil {
		return false
	}
	s.Close()
	return true
}

// ---------------------------------------------------------------- bindings

type acpArgs struct {
	Session   model.ID `json:"session"`
	Text      string   `json:"text"`
	Images    []string `json:"images"`
	Files     []string `json:"files"`
	Interrupt bool     `json:"interrupt"`
	RequestID string   `json:"requestId"`
	OptionID  string   `json:"optionId"`
	Kind      string   `json:"kind"`
	Query     string   `json:"query"`
	ModeID    string   `json:"modeId"`
	ModelID   string   `json:"modelId"`
	ID        string   `json:"id"`
	Value     any      `json:"value"`
}

// registerACPBindings adds the acp.* methods to the dispatcher table.
func registerACPBindings(b *Bindings, t map[string]func(context.Context, json.RawMessage) (any, error)) {
	s := b.s
	get := func(raw json.RawMessage) (acpArgs, *acp.Session, error) {
		a, err := decode[acpArgs](raw)
		if err != nil {
			return a, nil, err
		}
		h := s.Sessions.ACPSession(a.Session)
		if h == nil {
			return a, nil, errors.New("acp: not an ACP session: " + string(a.Session))
		}
		return a, h, nil
	}
	t["acp.prompt"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, h, err := get(raw)
		if err != nil {
			return nil, err
		}
		if err := h.Prompt(a.Text, a.Images, a.Files, a.Interrupt); err != nil {
			return nil, err
		}
		return h.State(), nil
	}
	t["acp.cancel"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		_, h, err := get(raw)
		if err != nil {
			return nil, err
		}
		return h.State(), h.Cancel()
	}
	t["acp.permission"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, h, err := get(raw)
		if err != nil {
			return nil, err
		}
		if err := h.Respond(a.RequestID, a.OptionID); err != nil {
			return nil, err
		}
		return h.State(), nil
	}
	t["acp.state"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		_, h, err := get(raw)
		if err != nil {
			return nil, err
		}
		return h.State(), nil
	}
	t["acp.mode"] = func(ctx context.Context, raw json.RawMessage) (any, error) {
		a, h, err := get(raw)
		if err != nil {
			return nil, err
		}
		return h.State(), h.SetMode(ctx, a.ModeID)
	}
	t["acp.model"] = func(ctx context.Context, raw json.RawMessage) (any, error) {
		a, h, err := get(raw)
		if err != nil {
			return nil, err
		}
		return h.State(), h.SetModel(ctx, a.ModelID)
	}
	t["acp.config"] = func(ctx context.Context, raw json.RawMessage) (any, error) {
		a, h, err := get(raw)
		if err != nil {
			return nil, err
		}
		return h.State(), h.SetConfig(ctx, a.ID, a.Value)
	}
	t["acp.complete"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		a, h, err := get(raw)
		if err != nil {
			return nil, err
		}
		switch a.Kind {
		case "command":
			return completeCommands(h.State().Commands, a.Query), nil
		case "file", "":
			return acpHostFor(s.Sessions).completeFiles(s, a.Session, a.Query), nil
		}
		return nil, errors.New("acp.complete: kind must be file or command")
	}
}

// ---------------------------------------------------------------- completion

// CommandHit is one slash-command suggestion.
type CommandHit struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Hint        string `json:"hint,omitempty"`
}

func completeCommands(cmds []acp.Command, query string) []CommandHit {
	q := strings.ToLower(strings.TrimPrefix(query, "/"))
	var pre, sub []CommandHit
	for _, c := range cmds {
		n := strings.ToLower(c.Name)
		hit := CommandHit{Name: c.Name, Description: c.Description, Hint: c.Hint}
		switch {
		case strings.HasPrefix(n, q):
			pre = append(pre, hit)
		case strings.Contains(n, q) || strings.Contains(strings.ToLower(c.Description), q):
			sub = append(sub, hit)
		}
	}
	out := append(pre, sub...)
	if len(out) > 30 {
		out = out[:30]
	}
	if out == nil {
		out = []CommandHit{}
	}
	return out
}

// FileHit is one @-mention suggestion.
type FileHit struct {
	Path string `json:"path"` // display path: relative to its folder
	Abs  string `json:"abs"`
	Dir  bool   `json:"dir,omitempty"`
}

type fileCache struct {
	at    time.Time
	files []FileHit
}

var skipDirs = map[string]bool{".git": true, "node_modules": true, "vendor": true, "dist": true, "build": true, "target": true, "bin": true, "obj": true, ".cce": true, ".next": true, "__pycache__": true, ".venv": true}

const (
	maxScanFiles = 20000
	maxScanDepth = 8
	maxScanTime  = 600 * time.Millisecond
	fileCacheTTL = 8 * time.Second
)

// projectRoots returns the folders a session may mention files from.
func projectRoots(s *Services, id model.ID) (roots []string, names []string) {
	sess, ok := s.Sessions.Get(id)
	if !ok {
		return nil, nil
	}
	if s.Projects != nil && sess.Project != "" {
		if p, ok := s.Projects.Get(sess.Project); ok {
			for _, f := range p.Folders {
				roots = append(roots, f.Path)
				names = append(names, f.Name)
			}
		}
	}
	if len(roots) == 0 {
		d := sess.Dir
		if d == "" {
			d = sess.Folder
		}
		roots, names = []string{d}, []string{filepath.Base(d)}
	}
	return
}

func (h *acpHost) completeFiles(s *Services, id model.ID, query string) []FileHit {
	h.mu.Lock()
	c, ok := h.files[id]
	h.mu.Unlock()
	if !ok || time.Since(c.at) > fileCacheTTL {
		roots, names := projectRoots(s, id)
		c = fileCache{at: time.Now(), files: scanFiles(roots, names)}
		h.mu.Lock()
		h.files[id] = c
		h.mu.Unlock()
	}
	return rankFiles(c.files, query, 40)
}

func scanFiles(roots, names []string) []FileHit {
	var out []FileHit
	deadline := time.Now().Add(maxScanTime)
	multi := len(roots) > 1
	for i, root := range roots {
		root := root
		base := root
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if len(out) >= maxScanFiles || time.Now().After(deadline) {
				return fs.SkipAll
			}
			rel, _ := filepath.Rel(base, p)
			if rel == "." {
				return nil
			}
			depth := strings.Count(rel, string(filepath.Separator))
			if d.IsDir() {
				if skipDirs[d.Name()] || (strings.HasPrefix(d.Name(), ".") && d.Name() != ".github") || depth >= maxScanDepth {
					return fs.SkipDir
				}
			}
			disp := filepath.ToSlash(rel)
			if multi && i < len(names) {
				disp = names[i] + "/" + disp
			}
			if d.IsDir() {
				disp += "/"
			}
			out = append(out, FileHit{Path: disp, Abs: p, Dir: d.IsDir()})
			return nil
		})
	}
	return out
}

// rankFiles filters by a case-insensitive query: base-name prefix first, then
// base-name substring, then path substring, then subsequence.
func rankFiles(files []FileHit, query string, limit int) []FileHit {
	q := strings.ToLower(strings.ReplaceAll(query, "\\", "/"))
	type scored struct {
		h FileHit
		s int
	}
	var hits []scored
	for _, f := range files {
		p := strings.ToLower(f.Path)
		base := strings.ToLower(filepath.Base(strings.TrimSuffix(f.Path, "/")))
		sc := -1
		switch {
		case q == "":
			sc = strings.Count(p, "/") * 10
			if f.Dir {
				sc += 5
			}
		case strings.HasPrefix(base, q):
			sc = 1
		case strings.Contains(base, q):
			sc = 2
		case strings.Contains(p, q):
			sc = 3
		case subsequence(p, q):
			sc = 4
		}
		if sc >= 0 {
			hits = append(hits, scored{f, sc*1000 + len(f.Path)})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].s < hits[j].s })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]FileHit, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.h)
	}
	return out
}

func subsequence(s, q string) bool {
	i := 0
	for _, r := range s {
		if i < len(q) && rune(q[i]) == r {
			i++
		}
	}
	return i == len(q)
}
