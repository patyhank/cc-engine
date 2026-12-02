package app

import (
	"context"
	"encoding/json"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Deps are the services the GUI wires together. Every field may be nil: the
// in-package fallbacks (fallback.go) fill the gaps so the GUI works while the
// other packages are still being written. Projects and Bus are real
// implementations (internal/projects, internal/bus).
type Deps struct {
	Projects  core.Projects
	Agents    core.Agents
	Worktrees core.Worktrees
	Tasks     core.Tasks
	Artifacts core.Artifacts
	Output    core.Output
	Bus       core.Bus

	// Extensions is optional (internal/exthost): panels, palette commands and
	// MCP tools contributed by extensions.
	Extensions Extensions

	// RelayExe is the absolute path of cc-engine.exe injected into agents for
	// MCP/hooks. Empty means os.Executable().
	RelayExe string
}

// Extensions is the optional surface of internal/exthost the GUI uses.
type Extensions interface {
	Panels() []extapi.Panel
	Commands() []extapi.Command
	RunCommand(ctx context.Context, id string, cc extapi.CommandContext) error
	MCPTools(session model.ID) []extapi.MCPTool
	CallMCP(ctx context.Context, session model.ID, name string, input json.RawMessage) (any, error)
}

// TaskHolder is optionally implemented by core.Tasks to pause the handoff
// countdown (the user started editing the card).
type TaskHolder interface {
	Hold(id model.ID) error
}
