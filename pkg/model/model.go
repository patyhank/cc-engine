// Package model holds the data types shared by the core, the GUI and
// extensions. It has no behaviour and imports nothing from this module, so
// that pkg/extapi (and future out-of-process extensions) can depend on it.
package model

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"
)

// ID identifies sessions, tasks, artifacts, events. Format: "<prefix>-<12 hex>".
type ID string

// NewID returns a random ID with the given prefix, e.g. NewID("t") -> "t-4f2a91c0be12".
func NewID(prefix string) ID {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return ID(prefix + "-" + hex.EncodeToString(b[:]))
}

// AgentID names a supported agent CLI.
type AgentID string

const (
	AgentClaude   AgentID = "claude"
	AgentCodex    AgentID = "codex"
	AgentOpenCode AgentID = "opencode"
	AgentGrok     AgentID = "grok"
	AgentAgy      AgentID = "agy"
)

// UsesACP reports whether the agent runs entirely over the Agent Client
// Protocol (cc-engine renders the conversation and owns the input box) instead
// of as a native TUI in a PTY.
func (a AgentID) UsesACP() bool {
	return a == AgentOpenCode || a == AgentGrok || a == AgentAgy
}

// Usage is the context-window / cost report of an ACP session (event "usage").
type Usage struct {
	Used     int64   `json:"used"`           // tokens currently in context
	Size     int64   `json:"size"`           // context window size
	Cost     float64 `json:"cost,omitempty"` // cumulative cost, when reported
	Currency string  `json:"currency,omitempty"`
}

// AllAgents lists the built-in agents in display order.
var AllAgents = []AgentID{AgentClaude, AgentCodex, AgentOpenCode, AgentGrok, AgentAgy}

// ModelRef is "agent:model", e.g. "claude:opus", "codex:gpt-5". Model may be
// empty ("claude:") meaning the agent's default.
type ModelRef string

// ---------------------------------------------------------------- projects

// Project groups related folders (e.g. backend repo + frontend repo + docs).
// One GUI instance holds many projects; tabs, tasks, worktrees and artifacts
// belong to exactly one project.
type Project struct {
	ID      ID        `json:"id"`
	Name    string    `json:"name"`
	Folders []Folder  `json:"folders"` // first is the default working folder
	Created time.Time `json:"created"`
	// DefaultAgent and DefaultModel override the global default agent for
	// new tabs of this project (empty: follow the global setting).
	DefaultAgent AgentID `json:"defaultAgent,omitempty"`
	DefaultModel string  `json:"defaultModel,omitempty"`
	// LastOpened is when the project was last switched to or opened (the
	// project browser sorts by it); zero for projects saved before it existed.
	LastOpened time.Time `json:"lastOpened,omitempty"`
}

// Folder is one directory of a project; usually a git repo root.
type Folder struct {
	Path  string `json:"path"`
	Name  string `json:"name"` // display name, default base name
	IsGit bool   `json:"isGit"`
}

// ---------------------------------------------------------------- sessions

// SessionState is what the GUI shows on a tab (herdr-style self-reported).
type SessionState string

const (
	StateIdle    SessionState = "idle"
	StateWorking SessionState = "working"
	StateBlocked SessionState = "blocked" // waiting on the user (approval, question)
	StateDone    SessionState = "done"
	StateError   SessionState = "error"
)

// Session is one tab: an agent running in a PTY inside the GUI.
type Session struct {
	ID         ID           `json:"id"`
	Title      string       `json:"title"` // task-first title, e.g. "併發登出"
	Agent      AgentID      `json:"agent"`
	Model      string       `json:"model,omitempty"`
	Project    ID           `json:"project"` // owning project; groups tabs in the title bar
	Folder     string       `json:"folder"`  // project folder this tab works in (worktree base)
	Dir        string       `json:"dir"`
	Worktree   string       `json:"worktree,omitempty"` // worktree name, if isolated
	Branch     string       `json:"branch,omitempty"`
	Task       ID           `json:"task,omitempty"`
	State      SessionState `json:"state"`
	AgentRef   string       `json:"agentRef,omitempty"`   // the agent's own session id (for resume)
	Transcript string       `json:"transcript,omitempty"` // path to the agent's transcript file, if known
	Created    time.Time    `json:"created"`
}

// ---------------------------------------------------------------- output

// OutputKind classifies a rendered output item (the "輸出" pane).
type OutputKind string

const (
	OutUser      OutputKind = "user"      // what the user typed
	OutAssistant OutputKind = "assistant" // markdown text from the agent
	OutTool      OutputKind = "tool"      // a tool call (collapsed row)
	OutHandoff   OutputKind = "handoff"   // a delegation proposal card
	OutArtifact  OutputKind = "artifact"  // an artifact chip
	OutNotice    OutputKind = "notice"    // extension decorator (e.g. root-cause reminder)
)

// OutputItem is one normalized entry of a session's transcript.
type OutputItem struct {
	ID      ID              `json:"id"`
	Session ID              `json:"session"`
	Kind    OutputKind      `json:"kind"`
	Time    time.Time       `json:"time"`
	Text    string          `json:"text,omitempty"` // markdown for user/assistant
	Tool    *ToolCall       `json:"tool,omitempty"`
	Ref     ID              `json:"ref,omitempty"`    // task / artifact id for handoff / artifact kinds
	Source  string          `json:"source,omitempty"` // extension id for notices
	Data    json.RawMessage `json:"data,omitempty"`
}

// ToolCall is a summarized tool invocation.
type ToolCall struct {
	Name    string `json:"name"`
	Summary string `json:"summary"` // e.g. "auth/rotate.go · +38 −12"
	Status  string `json:"status,omitempty"`
}

// ---------------------------------------------------------------- tasks

// TaskMode is how a delegated task runs.
type TaskMode string

const (
	ModeInteractive TaskMode = "interactive" // a new tab with the agent's TUI
	ModeHeadless    TaskMode = "headless"    // background, agent's print/exec mode
)

// TaskState is the lifecycle of a task.
type TaskState string

const (
	TaskProposed  TaskState = "proposed" // handoff card shown, waiting/counting down
	TaskQueued    TaskState = "queued"
	TaskRunning   TaskState = "running"
	TaskBlocked   TaskState = "blocked"
	TaskDone      TaskState = "done"
	TaskFailed    TaskState = "failed"
	TaskCancelled TaskState = "cancelled"
)

// FileRef points at a file or a line range.
type FileRef struct {
	Path      string `json:"path"`
	StartLine int    `json:"startLine,omitempty"`
	EndLine   int    `json:"endLine,omitempty"`
}

// HandoffPacket is the context an agent hands to another when delegating.
type HandoffPacket struct {
	Summary   string    `json:"summary"` // conversation summary
	Files     []FileRef `json:"files,omitempty"`
	Logs      []string  `json:"logs,omitempty"`
	Artifacts []ID      `json:"artifacts,omitempty"`
	Images    []string  `json:"images,omitempty"` // absolute paths under ~/.cce/attachments
	Notes     string    `json:"notes,omitempty"`  // user supplement typed on the card
}

// Supplement is extra instruction added to a running task.
type Supplement struct {
	ID        ID        `json:"id"`
	Text      string    `json:"text"`
	Images    []string  `json:"images,omitempty"`
	Interrupt bool      `json:"interrupt"` // true: send now; false: queue until idle
	Sent      bool      `json:"sent"`
	Created   time.Time `json:"created"`
}

// PermissionOption is one choice of an agent's permission request.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // allow_once | allow_always | reject_once | reject_always
}

// PermissionRequest is a headless task's pending permission request (the task
// is blocked until the user picks an option).
type PermissionRequest struct {
	ID      ID                 `json:"id"`
	Title   string             `json:"title"`
	Kind    string             `json:"kind,omitempty"`
	Detail  string             `json:"detail,omitempty"`
	Options []PermissionOption `json:"options"`
	Created time.Time          `json:"created"`
}

// Task is the unit of work. Tasks are agent-agnostic: Agent is whoever is
// working on it now and may change (handoff) while the worktree stays.
type Task struct {
	ID          ID                  `json:"id"`
	Parent      ID                  `json:"parent,omitempty"`
	Depth       int                 `json:"depth"`
	Title       string              `json:"title"`
	Goal        string              `json:"goal"`
	DoneWhen    string              `json:"doneWhen,omitempty"`
	Agent       AgentID             `json:"agent"`
	Model       string              `json:"model,omitempty"`
	Mode        TaskMode            `json:"mode"`
	Worktree    string              `json:"worktree,omitempty"` // name; branch derives from the task title
	Project     ID                  `json:"project"`
	Folder      string              `json:"folder"` // project folder (git repo) the worktree is based on
	Dir         string              `json:"dir"`
	Session     ID                  `json:"session,omitempty"` // GUI tab running it (interactive)
	State       TaskState           `json:"state"`
	Handoff     HandoffPacket       `json:"handoff"`
	Supplements []Supplement        `json:"supplements,omitempty"`
	Permissions []PermissionRequest `json:"permissions,omitempty"` // pending, while blocked
	Result      string              `json:"result,omitempty"`
	ProposedBy  ID                  `json:"proposedBy,omitempty"` // session that proposed it
	Created     time.Time           `json:"created"`
	Updated     time.Time           `json:"updated"`
}

// ---------------------------------------------------------------- artifacts

// ArtifactKind names a renderer. Core kinds are listed; extensions add more.
type ArtifactKind string

const (
	KindMarkdown ArtifactKind = "markdown"
	KindHTML     ArtifactKind = "html"
	KindMermaid  ArtifactKind = "mermaid"
	KindImage    ArtifactKind = "image"
	KindPlan     ArtifactKind = "plan"
)

// ArtifactVersion is one immutable version. Files maps relative paths to
// contents; single-file kinds use the key "index".
type ArtifactVersion struct {
	N       int               `json:"n"`
	Files   map[string][]byte `json:"files"`
	Author  string            `json:"author"` // "claude", "ext.council", "user"
	Note    string            `json:"note,omitempty"`
	Created time.Time         `json:"created"`
}

// Comment is feedback on an artifact version, sent back to an agent.
type Comment struct {
	ID      ID        `json:"id"`
	Version int       `json:"version"`
	Anchor  string    `json:"anchor,omitempty"` // kind-specific selector (element path, line range)
	Text    string    `json:"text"`
	Images  []string  `json:"images,omitempty"`
	Sent    bool      `json:"sent"`
	Created time.Time `json:"created"`
}

// Artifact is a deliverable shown in the right panel.
type Artifact struct {
	ID       ID                `json:"id"`
	Kind     ArtifactKind      `json:"kind"`
	Title    string            `json:"title"`
	Project  ID                `json:"project,omitempty"`
	Session  ID                `json:"session,omitempty"`
	Task     ID                `json:"task,omitempty"`
	Versions []ArtifactVersion `json:"versions"`
	Comments []Comment         `json:"comments,omitempty"`
	Created  time.Time         `json:"created"`
	Updated  time.Time         `json:"updated"`
}

// Latest returns the newest version, or nil.
func (a *Artifact) Latest() *ArtifactVersion {
	if len(a.Versions) == 0 {
		return nil
	}
	return &a.Versions[len(a.Versions)-1]
}

// ---------------------------------------------------------------- events

// EventKind names an event on the bus.
type EventKind string

const (
	EvSessionStarted EventKind = "session.started"
	EvSessionState   EventKind = "session.state"
	EvSessionExited  EventKind = "session.exited"
	EvOutput         EventKind = "output.item"
	EvHook           EventKind = "hook"      // normalized hook event (data: HookEvent)
	EvTask           EventKind = "task"      // data: Task
	EvArtifact       EventKind = "artifact"  // data: Artifact (without file bodies)
	EvApproval       EventKind = "approval"  // data: Approval
	EvNotify         EventKind = "notify"    // data: Notification
	EvExtension      EventKind = "extension" // extension-defined; Data carries its own payload
	EvUsage          EventKind = "usage"     // data: usage.Snapshot (Agents holds the changed agent only)
	EvACPUsage       EventKind = "acp.usage" // token/context usage of an ACP session (data: Usage)
	EvACP            EventKind = "acp"       // ACP session state delta (data: {type, ...}); UIs refetch acp.state
)

// Event is the envelope on the bus and in ~/.cce/inbox.jsonl.
type Event struct {
	ID      ID              `json:"id"`
	Kind    EventKind       `json:"kind"`
	Time    time.Time       `json:"time"`
	Session ID              `json:"session,omitempty"`
	Task    ID              `json:"task,omitempty"`
	Source  string          `json:"source,omitempty"` // "hook:claude", "ext.council", "core"
	Data    json.RawMessage `json:"data,omitempty"`
}

// HookEvent is a hook payload normalized across agents.
type HookEvent struct {
	Agent      AgentID         `json:"agent"`
	Name       string          `json:"name"`                 // normalized: SessionStart, UserPromptSubmit, PreToolUse, PostToolUse, Notification, Stop, SessionEnd
	AgentRef   string          `json:"agentRef,omitempty"`   // agent's own session id
	Transcript string          `json:"transcript,omitempty"` // transcript path if the agent gave one
	Cwd        string          `json:"cwd,omitempty"`
	Tool       string          `json:"tool,omitempty"`
	Prompt     string          `json:"prompt,omitempty"`
	Message    string          `json:"message,omitempty"`
	Raw        json.RawMessage `json:"raw"`
}

// Approval is a pending permission request surfaced above the input.
type Approval struct {
	ID      ID     `json:"id"`
	Session ID     `json:"session"`
	Summary string `json:"summary"` // e.g. "go test -race ./auth/..."
	Detail  string `json:"detail,omitempty"`
}

// Notification is a toast / status-bar message.
type Notification struct {
	Level string `json:"level"` // info | warn | error
	Text  string `json:"text"`
	Ref   ID     `json:"ref,omitempty"`
}
