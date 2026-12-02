// Package extapi is the only surface extensions may use. Built-in extensions
// (ext/...) must import only pkg/extapi and pkg/model from this module; a
// lint test (internal/archtest) enforces it. Out-of-process extensions will
// speak the same API over stdio JSON-RPC later.
package extapi

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/patyhank/cc-engine/pkg/model"
)

// Permission declares what an extension may do; shown in Settings > 擴充功能.
type Permission string

const (
	PermCallModels     Permission = "models" // run agent CLIs headless
	PermReadProject    Permission = "project.read"
	PermWriteProject   Permission = "project.write"
	PermWriteArtifacts Permission = "artifacts.write"
	PermAgentSkills    Permission = "agent.skills" // write skills into agent sessions
)

// Manifest describes an extension and what it contributes.
type Manifest struct {
	ID          string       `json:"id"` // "ext.council"
	Name        string       `json:"name"`
	Version     string       `json:"version"`
	Description string       `json:"description"`
	Builtin     bool         `json:"builtin"`
	Permissions []Permission `json:"permissions"`
	Contributes Contributes  `json:"contributes"`
}

// Contributes lists contribution points. Handlers are Go funcs for built-in
// extensions; for external ones they become JSON-RPC methods.
type Contributes struct {
	Commands      []Command       `json:"commands,omitempty"`
	MCPTools      []MCPTool       `json:"mcpTools,omitempty"`
	Hooks         []string        `json:"hooks,omitempty"` // normalized hook names to receive via OnHook
	ArtifactKinds []ArtifactKind  `json:"artifactKinds,omitempty"`
	Panels        []Panel         `json:"panels,omitempty"`
	Tabs          []Tab           `json:"tabs,omitempty"`
	StatusItems   []StatusItem    `json:"statusItems,omitempty"`
	Settings      json.RawMessage `json:"settings,omitempty"` // JSON schema
}

// CommandContext is what the user had in focus when the command ran.
type CommandContext struct {
	Project   model.ID `json:"project,omitempty"`
	Session   model.ID `json:"session,omitempty"`
	Artifact  model.ID `json:"artifact,omitempty"`
	Selection string   `json:"selection,omitempty"`
}

// Command appears in the palette (Ctrl+Shift+P) and may have a keybinding.
type Command struct {
	ID         string                                                    `json:"id"` // "council.open"
	Title      string                                                    `json:"title"`
	Keybinding string                                                    `json:"keybinding,omitempty"` // "Ctrl+Shift+K"
	Run        func(ctx context.Context, h Host, c CommandContext) error `json:"-"`
}

// MCPTool is exposed to every agent as "<ext short id>_<name>" (e.g. council_start).
type MCPTool struct {
	Name        string                                                                                 `json:"name"`
	Description string                                                                                 `json:"description"`
	InputSchema json.RawMessage                                                                        `json:"inputSchema"`
	Handle      func(ctx context.Context, h Host, caller model.ID, input json.RawMessage) (any, error) `json:"-"`
}

// ArtifactKind registers a renderer: a web bundle served to the right panel.
// Entry is a path inside Assets; the page receives the artifact via
// window.cce.artifact (see app/web/README.md).
type ArtifactKind struct {
	Kind   model.ArtifactKind `json:"kind"`
	Title  string             `json:"title"`
	Assets map[string][]byte  `json:"-"`
	Entry  string             `json:"entry"`
}

// Panel is a right-panel view (beside 成品 / 任務), rendered from web assets.
type Panel struct {
	ID     string            `json:"id"`
	Title  string            `json:"title"`
	Icon   string            `json:"icon"`
	Assets map[string][]byte `json:"-"`
	Entry  string            `json:"entry"`
}

// Tab is a full-window tab (like the council tab), rendered from web assets.
type Tab = Panel

// StatusItem is text in the status bar, updated through UI().SetStatus.
type StatusItem struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Extension is implemented by every extension.
type Extension interface {
	Manifest() Manifest
	Activate(ctx context.Context, h Host) error
	Deactivate() error
}

// HookHandler may be implemented to receive hook events listed in Contributes.Hooks.
type HookHandler interface {
	OnHook(ctx context.Context, h Host, ev model.HookEvent, session model.ID)
}

// ViewHandler may be implemented to serve the calls made by the extension's own
// panels, tabs and artifact renderers. The page calls
// mygo.call("cce.Call", "ext.call", {ext, view, method, args}) and the core
// routes it here; view is the calling panel/tab id (may be empty).
type ViewHandler interface {
	HandleView(ctx context.Context, h Host, view, method string, args json.RawMessage) (any, error)
}

// Host is the core's API for extensions.
type Host interface {
	Projects() ProjectsAPI
	Agents() AgentsAPI
	Sessions() SessionsAPI
	Tasks() TasksAPI
	Artifacts() ArtifactsAPI
	UI() UIAPI
	Events() EventsAPI
	// Storage returns the extension's private directory (~/.cce/ext/<id>), created on demand.
	Storage() string
	Settings(v any) error // decode the extension's settings into v
	Log() *slog.Logger
}

// CompleteRequest runs one prompt through an agent CLI in headless mode.
type CompleteRequest struct {
	Model    model.ModelRef `json:"model"` // "claude:opus"
	System   string         `json:"system,omitempty"`
	Prompt   string         `json:"prompt"`
	Dir      string         `json:"dir,omitempty"`      // default: a temp dir
	ReadOnly bool           `json:"readOnly,omitempty"` // deny write/exec tools where the CLI allows
	JSON     bool           `json:"json,omitempty"`     // ask for a JSON-only answer
}

// Usage is token accounting parsed from the CLI's JSON output (0 if unknown).
type Usage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
}

// CompleteResponse is the final text of a headless run.
type CompleteResponse struct {
	Text  string `json:"text"`
	Usage Usage  `json:"usage"`
}

type ProjectsAPI interface {
	List() []model.Project
	Get(id model.ID) (model.Project, bool)
}

type AgentsAPI interface {
	List(ctx context.Context) ([]AgentInfo, error)
	Complete(ctx context.Context, req CompleteRequest) (CompleteResponse, error)
}

// AgentInfo is detection/login state (never credential contents).
type AgentInfo struct {
	ID        model.AgentID `json:"id"`
	Name      string        `json:"name"`
	Installed bool          `json:"installed"`
	Version   string        `json:"version,omitempty"`
	LoggedIn  string        `json:"loggedIn"` // "yes" | "no" | "expiring" | "unknown"
	Models    []string      `json:"models,omitempty"`
}

type SessionsAPI interface {
	List() []model.Session
	Get(id model.ID) (model.Session, bool)
	// Send types text into a session's native input (bracketed paste). If
	// queue is true and the agent is busy, it is delivered when idle.
	Send(id model.ID, text string, queue bool) error
	Output(id model.ID, limit int) []model.OutputItem
}

// Proposal is what an agent (or extension) submits to delegate work.
type Proposal struct {
	Title     string              `json:"title"`
	Goal      string              `json:"goal"`
	DoneWhen  string              `json:"doneWhen,omitempty"`
	Project   model.ID            `json:"project,omitempty"` // default: the proposer's project (cross-project delegation allowed)
	Folder    string              `json:"folder,omitempty"`  // default: the proposer's folder
	Agent     model.AgentID       `json:"agent,omitempty"`   // suggestion; user may change
	Model     string              `json:"model,omitempty"`
	Mode      model.TaskMode      `json:"mode,omitempty"`
	Isolate   bool                `json:"isolate"` // new worktree named after the task
	Handoff   model.HandoffPacket `json:"handoff"`
	AutoSendS int                 `json:"autoSendSeconds,omitempty"` // countdown; 0 = wait for the user
	// BranchHint is an optional English slug for the worktree branch ("fix/concurrent-logout").
	BranchHint string `json:"branchHint,omitempty"`
}

type TasksAPI interface {
	Propose(ctx context.Context, from model.ID, p Proposal) (model.Task, error)
	Get(id model.ID) (model.Task, bool)
	Wait(ctx context.Context, id model.ID) (model.Task, error)
	Supplement(id model.ID, s model.Supplement) error
}

type ArtifactsAPI interface {
	Create(ctx context.Context, a model.Artifact) (model.Artifact, error) // Versions[0] is the first version
	Update(ctx context.Context, id model.ID, v model.ArtifactVersion) (model.Artifact, error)
	Get(id model.ID) (model.Artifact, bool)
}

type UIAPI interface {
	Notify(n model.Notification)
	SetStatus(itemID, text string)
	// Decorate adds an extension notice to a session's output (e.g. root-cause reminder).
	Decorate(session model.ID, item model.OutputItem)
	// Post sends a JSON message to the extension's own panel/tab page.
	Post(viewID string, msg any) error
	Confirm(ctx context.Context, title, body string) (bool, error)
}

type EventsAPI interface {
	Subscribe(kinds ...model.EventKind) (<-chan model.Event, func())
	Publish(ev model.Event)
}
