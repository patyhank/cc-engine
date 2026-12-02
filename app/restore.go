package app

// Session restore: the open tabs are kept in ~/.cce/sessions.json (atomic
// rewrite on every change) so the next launch can bring them back and resume
// each agent's own conversation. There is no daemon: the agent processes die
// with the window; what survives is the conversation (the agent's own store).

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

// savedTab is one persisted tab.
type savedTab struct {
	ID         model.ID      `json:"id"`
	Agent      model.AgentID `json:"agent"`
	Protocol   string        `json:"protocol"` // "pty" or "acp"
	Project    model.ID      `json:"project"`
	Folder     string        `json:"folder"`
	Dir        string        `json:"dir"`
	Worktree   string        `json:"worktree,omitempty"`
	Branch     string        `json:"branch,omitempty"`
	Task       model.ID      `json:"task,omitempty"`
	Model      string        `json:"model,omitempty"`
	Title      string        `json:"title,omitempty"`
	AgentRef   string        `json:"agentRef,omitempty"`   // the agent's own conversation id
	Transcript string        `json:"transcript,omitempty"` // claude: the persisted transcript file
	Created    time.Time     `json:"created"`
}

// savedState is the content of sessions.json.
type savedState struct {
	Version int        `json:"version"`
	Active  model.ID   `json:"active,omitempty"`
	Tabs    []savedTab `json:"tabs"`
}

func sessionsPath() string { return filepath.Join(paths.Home(), "sessions.json") }

func protocolOf(a model.AgentID) string {
	if a.UsesACP() {
		return "acp"
	}
	return "pty"
}

// snapshotState turns the session list (tab order) into the persisted form.
// Ended tabs are not kept: there is nothing left to continue.
func snapshotState(list []model.Session, active model.ID) savedState {
	st := savedState{Version: 1, Tabs: []savedTab{}}
	for _, s := range list {
		if s.State == model.StateDone {
			continue
		}
		st.Tabs = append(st.Tabs, savedTab{
			ID: s.ID, Agent: s.Agent, Protocol: protocolOf(s.Agent), Project: s.Project, Folder: s.Folder, Dir: s.Dir,
			Worktree: s.Worktree, Branch: s.Branch, Task: s.Task, Model: s.Model, Title: s.Title,
			AgentRef: s.AgentRef, Transcript: s.Transcript, Created: s.Created,
		})
		if s.ID == active {
			st.Active = active
		}
	}
	return st
}

func loadSavedState(path string) savedState {
	var st savedState
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

// sessionStore writes savedState atomically, skipping writes that change
// nothing.
type sessionStore struct {
	mu   sync.Mutex
	path string
	last []byte
}

func (s *sessionStore) save(st savedState) {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if bytes.Equal(b, s.last) {
		return
	}
	tmp := s.path + ".tmp"
	if os.MkdirAll(filepath.Dir(s.path), 0o755) != nil || os.WriteFile(tmp, b, 0o644) != nil {
		return
	}
	if os.Rename(tmp, s.path) == nil {
		s.last = b
	}
}

// restoreEnv is what planRestore needs to know about the machine.
type restoreEnv struct {
	hasProject func(model.ID) bool
	dirExists  func(string) bool
	fileExists func(string) bool
}

func realRestoreEnv(hasProject func(model.ID) bool) restoreEnv {
	return restoreEnv{
		hasProject: hasProject,
		dirExists:  func(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() },
		fileExists: func(p string) bool { fi, err := os.Stat(p); return err == nil && !fi.IsDir() },
	}
}

// restoreItem is a tab to bring back: the request to open it with and a
// notice to show once it is open.
type restoreItem struct {
	Tab    savedTab
	Req    core.OpenRequest
	Notice string
}

// planRestore decides which saved tabs come back and how each is resumed.
//   - tabs of a missing project, or whose folder is gone, are dropped;
//   - a vanished worktree falls back to the project folder (with a notice);
//   - claude resumes only when its transcript file exists (a conversation that
//     never got a prompt was never persisted); codex resumes by its thread id;
//     ACP agents pass their sessionId (session/load when advertised, else a
//     new session plus a notice, see OpenACP).
func planRestore(st savedState, env restoreEnv) []restoreItem {
	var out []restoreItem
	for _, t := range st.Tabs {
		if t.Agent == "" || (env.hasProject != nil && !env.hasProject(t.Project)) {
			continue
		}
		dir, notice := t.Dir, ""
		if dir == "" || !env.dirExists(dir) {
			if t.Folder == "" || !env.dirExists(t.Folder) {
				continue
			}
			if t.Worktree != "" {
				notice = "原本的工作樹已不存在,改在專案資料夾開啟"
			}
			dir, t.Worktree, t.Branch = t.Folder, "", ""
		}
		resume := ""
		switch {
		case t.AgentRef == "":
		case t.Agent == model.AgentClaude:
			if t.Transcript != "" && env.fileExists(t.Transcript) {
				resume = t.AgentRef
			}
		default:
			resume = t.AgentRef
		}
		out = append(out, restoreItem{Tab: t, Notice: notice, Req: core.OpenRequest{
			Project: t.Project, Folder: t.Folder, Dir: dir, Agent: t.Agent, Model: t.Model, Title: t.Title,
			Worktree: t.Worktree, Branch: t.Branch, Task: t.Task, Resume: resume,
		}})
	}
	return out
}
