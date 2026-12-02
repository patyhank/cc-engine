package app

import (
	"fmt"

	"github.com/patyhank/cc-engine/internal/bus"
	"github.com/patyhank/cc-engine/internal/projects"
)

// Services is the wired object graph: the dependencies (fallbacks filled in)
// plus the session manager the GUI implements.
type Services struct {
	Deps
	Sessions *Manager
}

// Wire fills every nil dependency with an in-package fallback (real
// projects/bus) and builds the session manager. Other owners' constructors
// are called here once their packages are ready; until then callers pass them
// in through Deps.
func Wire(d Deps, newTerm termFactory) (*Services, error) {
	if d.Projects == nil {
		st, err := projects.Open("")
		if err != nil {
			return nil, fmt.Errorf("open projects: %w", err)
		}
		d.Projects = st
	}
	if d.Bus == nil {
		d.Bus = bus.New()
	}
	if d.Agents == nil {
		d.Agents = fallbackAgents{}
	}
	if d.Worktrees == nil {
		d.Worktrees = fallbackWorktrees{}
	}
	if d.Tasks == nil {
		d.Tasks = newMemTasks()
	}
	if d.Artifacts == nil {
		d.Artifacts = newMemArtifacts()
	}
	if d.Output == nil {
		d.Output = newMemOutput()
	}
	s := &Services{Deps: d}
	s.Sessions = NewManager(&s.Deps, newTerm)
	return s, nil
}
