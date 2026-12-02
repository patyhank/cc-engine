// Package core defines the service interfaces the GUI wires together. Each
// implementation lives in its own package and depends only on these
// interfaces and pkg/model, never on another implementation package.
package core

import (
	"context"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Bus is the in-process event bus (see internal/bus).
type Bus interface {
	Publish(ev model.Event)
	Subscribe(kinds ...model.EventKind) (<-chan model.Event, func())
}

// LaunchRequest asks for the argv/env to start an agent (internal/agents).
type LaunchRequest struct {
	Agent       model.AgentID
	Model       string
	Dir         string
	ExtraDirs   []string // other folders of the same project (claude --add-dir etc.)
	Session     model.ID
	Prompt      string   // initial prompt (may be empty for interactive)
	Images      []string // absolute paths
	Resume      string   // agent's own session id to resume
	Interactive bool     // TUI in a PTY (true) or headless print/exec (false)
	RelayExe    string   // absolute path of cc-engine.exe, for MCP/hooks injection
	Project     model.ID // owning project, selects project-scoped user MCP servers (may be empty)
	Task        model.ID // task this launch works on (exported as CCE_TASK_ID)
	Depth       int      // delegation depth of that task (exported as CCE_DEPTH)
	ExtraArgs   []string // extra CLI flags inserted before the prompt (claude: --plugin-dir); other agents ignore them
	// Protocol selects the transport: "" is the agent's native CLI (TUI in a
	// PTY, or print mode), "acp" the Agent Client Protocol over stdio (agy,
	// opencode and grok; see model.AgentID.UsesACP). With "acp" the plan's
	// Argv starts the ACP server and plan.ACP carries everything that travels
	// inside the protocol (MCP servers, first prompt, resume id).
	Protocol string
}

// ACPSpec is the protocol-level half of an ACP launch plan.
type ACPSpec struct {
	Session   model.ID
	Prompt    string   // first prompt, may be empty
	Images    []string // absolute paths
	Resume    string   // agent session id for session/load
	Model     string   // applied through session/set_config_option or set_model
	ExtraDirs []string
	MCP       []MCPServer // injected through session/new, no config file written
}

// MCPServer is an MCP server handed to the agent in session/new. Type is ""
// (stdio, Command/Args/Env), "http" or "sse" (URL/Headers).
type MCPServer struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
	Type    string
	URL     string
	Headers map[string]string
}

// LaunchPlan is a zero-footprint command line: all integration is injected
// through flags/env/temp files under RunDir; nothing in the agent's own
// config directories is modified.
type LaunchPlan struct {
	Argv    []string
	Env     []string // extra KEY=VALUE
	Dir     string
	Cleanup func() // removes temp files
	// Protocol is "" for a native CLI or "acp"; ACP is set when "acp".
	Protocol string
	ACP      *ACPSpec
}

// Agents is implemented by internal/agents.
type Agents interface {
	extapi.AgentsAPI
	Launch(ctx context.Context, req LaunchRequest) (LaunchPlan, error)
	Models(ctx context.Context, id model.AgentID) ([]string, error)
	LoginArgv(id model.AgentID) []string // command to run in a tab to log in
}

// OpenRequest opens a new session tab.
type OpenRequest struct {
	Project  model.ID
	Folder   string
	Agent    model.AgentID
	Model    string
	Title    string // task-first title
	Dir      string
	Worktree string // name, if isolated (already created)
	Branch   string
	Task     model.ID
	Prompt   string
	Images   []string
	Resume   string
}

// Sessions is implemented by the GUI (app), since PTYs live in the app.
type Sessions interface {
	extapi.SessionsAPI
	Open(ctx context.Context, req OpenRequest) (model.Session, error)
	SetState(id model.ID, st model.SessionState)
}

// Output stores normalized output items per session (internal/transcript).
type Output interface {
	Append(item model.OutputItem)
	List(session model.ID, limit int) []model.OutputItem
	// Ingest reads new entries from a transcript file for the session.
	Ingest(session model.ID, agent model.AgentID, transcriptPath string) error
}

// Worktrees is implemented by internal/worktree.
type Worktrees interface {
	Create(ctx context.Context, opts WorktreeCreate) (WorktreeInfo, error)
	List(ctx context.Context, repo string) ([]WorktreeInfo, error)
	Status(ctx context.Context, wt WorktreeInfo) (WorktreeInfo, error)
	Diff(ctx context.Context, wt WorktreeInfo) (string, error)
	Precheck(ctx context.Context, wt WorktreeInfo) (conflicts []string, err error)
	Land(ctx context.Context, wt WorktreeInfo, opts LandOptions) error
	Remove(ctx context.Context, wt WorktreeInfo, force bool) error
}

type WorktreeCreate struct {
	Repo         string
	Title        string // task title; Name/Branch derive from it when empty
	Name         string
	Branch       string
	Base         string // default HEAD
	CopyFiles    []string
	Setup        []string // shell commands run inside the new worktree
	CarryChanges bool
	Hint         string // optional English slug hint for the branch name (the delegate tool's branchHint)
}

type WorktreeInfo struct {
	Repo, Name, Branch, Path, Base string
	Ahead, Behind, Dirty           int
}

type LandStrategy string

const (
	LandSquash LandStrategy = "squash"
	LandMerge  LandStrategy = "merge"
	LandRebase LandStrategy = "rebase"
	LandPR     LandStrategy = "pr"
)

type LandOptions struct {
	Strategy LandStrategy
	Message  string
	Checks   []string // commands that must pass first
	Cleanup  bool     // remove worktree + branch afterwards
}

// Tasks is implemented by internal/tasks.
type Tasks interface {
	extapi.TasksAPI
	List() []model.Task
	Confirm(ctx context.Context, id model.ID, edit *extapi.Proposal) (model.Task, error) // send a proposed task
	Cancel(id model.ID) error
	Update(t model.Task) error // state changes reported by sessions/hooks
}

// Artifacts is implemented by internal/artifacts.
type Artifacts interface {
	extapi.ArtifactsAPI
	List(session model.ID) []model.Artifact
	AddComment(id model.ID, c model.Comment) (model.Artifact, error)
	MarkSent(id model.ID, commentIDs []model.ID) error
	Kinds() []extapi.ArtifactKind
	RegisterKind(k extapi.ArtifactKind)
}

// Projects is implemented by internal/projects (~/.cce/projects.json).
type Projects interface {
	List() []model.Project
	Get(id model.ID) (model.Project, bool)
	Create(name string, folders ...string) (model.Project, error)
	AddFolder(id model.ID, path string) (model.Project, error)
	RemoveFolder(id model.ID, path string) (model.Project, error)
	Rename(id model.ID, name string) (model.Project, error)
	Delete(id model.ID) error
	// ForPath returns the project containing path (a folder or a worktree of one).
	ForPath(path string) (model.Project, bool)
}

// Clock is injectable for tests.
type Clock func() time.Time
