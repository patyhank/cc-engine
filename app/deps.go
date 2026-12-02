package app

import (
	"context"
	"encoding/json"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/exthost"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Deps are the services the GUI wires together. Wire (tests) fills nil fields
// with in-package fallbacks (fallback.go); WireReal (the GUI) with the real
// implementations (agents, worktree, tasks, artifacts, transcript, exthost).
type Deps struct {
	Projects  core.Projects
	Agents    core.Agents
	Worktrees core.Worktrees
	Tasks     core.Tasks
	Artifacts core.Artifacts
	Output    core.Output
	Bus       core.Bus

	// Extensions is optional (internal/exthost): panels, palette commands,
	// MCP tools and page calls contributed by extensions.
	Extensions Extensions

	// RelayExe is the absolute path of cc-engine.exe injected into agents for
	// MCP/hooks. Empty means os.Executable().
	RelayExe string

	// PluginArgs returns extra claude flags for a new session (the skills
	// extension's --plugin-dir). May be nil.
	PluginArgs func() []string
	// StopDecision lets the root-cause extension block a Stop hook in enforce
	// mode. May be nil.
	StopDecision func(session model.ID) (block bool, reason string)
}

// Extensions is the surface of internal/exthost the GUI uses; *exthost.Manager
// implements it.
type Extensions interface {
	Views() []exthost.View
	ArtifactKinds() []exthost.KindInfo
	Commands() []exthost.CommandInfo
	RunCommand(ctx context.Context, id string, cc extapi.CommandContext) error
	Tools() []exthost.ToolDef
	CallTool(ctx context.Context, caller model.ID, name string, input json.RawMessage) (exthost.ToolResult, error)
	HandleView(ctx context.Context, ext, view, method string, args json.RawMessage) (any, error)
	Asset(ext, area, id, name string) ([]byte, bool)
}

// TaskHolder is optionally implemented by core.Tasks to pause the handoff
// countdown (the user started editing the card). *tasks.Engine does.
type TaskHolder interface {
	Hold(id model.ID) error
}

// Countdowner is optionally implemented by core.Tasks to report the auto-send
// state of a proposed task. *tasks.Engine does.
type Countdowner interface {
	Countdown(id model.ID) (remaining time.Duration, held, ok bool)
}
