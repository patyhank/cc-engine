package app

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/patyhank/cc-engine/ext/council"
	"github.com/patyhank/cc-engine/ext/design"
	"github.com/patyhank/cc-engine/ext/rootcause"
	"github.com/patyhank/cc-engine/ext/skills"
	"github.com/patyhank/cc-engine/internal/acp"
	"github.com/patyhank/cc-engine/internal/agents"
	"github.com/patyhank/cc-engine/internal/artifacts"
	"github.com/patyhank/cc-engine/internal/bus"
	"github.com/patyhank/cc-engine/internal/exthost"
	"github.com/patyhank/cc-engine/internal/projects"
	"github.com/patyhank/cc-engine/internal/tasks"
	"github.com/patyhank/cc-engine/internal/transcript"
	"github.com/patyhank/cc-engine/internal/worktree"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// defaultAutoSendS is the handoff card countdown when a proposal sets none
// (the countdown pauses as soon as the user edits the card).
const defaultAutoSendS = 10

// Services is the wired object graph: the dependencies plus the session
// manager the GUI implements.
type Services struct {
	Deps
	Sessions *Manager
	// UI is the exthost.UISink the extensions talk to; the GUI attaches itself.
	UI *uiSink

	closers []func()
}

// Close stops the engines started by WireReal (extensions, task countdowns).
func (s *Services) Close() {
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
	s.closers = nil
}

// base opens the projects store and the bus, which are always real.
func base(d Deps) (Deps, error) {
	if d.Projects == nil {
		st, err := projects.Open("")
		if err != nil {
			return d, fmt.Errorf("open projects: %w", err)
		}
		d.Projects = st
	}
	if d.Bus == nil {
		d.Bus = bus.New()
	}
	return d, nil
}

// Wire fills every nil dependency with an in-package fallback (real
// projects/bus) and builds the session manager. It is for tests; the GUI
// uses WireReal.
func Wire(d Deps, newTerm termFactory) (*Services, error) {
	d, err := base(d)
	if err != nil {
		return nil, err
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
	s := &Services{Deps: d, UI: newUISink(d.Bus, d.Output)}
	s.Sessions = NewManager(&s.Deps, newTerm)
	return s, nil
}

// WireReal builds the real object graph: projects, bus, agents, worktrees,
// transcript store, artifact store, task engine and the extension host with
// the built-in extensions (design, council, rootcause, skills). Fields the
// caller already set are kept.
func WireReal(d Deps, newTerm termFactory) (*Services, error) {
	d, err := base(d)
	if err != nil {
		return nil, err
	}
	if d.RelayExe == "" {
		d.RelayExe, _ = os.Executable()
	}
	if d.Agents == nil {
		d.Agents = agents.New(agents.Options{})
	}
	if d.Worktrees == nil {
		d.Worktrees = worktree.New()
	}
	if d.Output == nil {
		d.Output = transcript.New(d.Bus)
	}
	if d.Artifacts == nil {
		a, err := artifacts.New(d.Bus, nil)
		if err != nil {
			return nil, fmt.Errorf("open artifacts: %w", err)
		}
		d.Artifacts = a
	}
	s := &Services{Deps: d, UI: newUISink(d.Bus, d.Output)}
	s.Sessions = NewManager(&s.Deps, newTerm) // tasks need the sessions, sessions look tasks up lazily

	if s.Tasks == nil {
		var eng *tasks.Engine
		// Headless ACP permission policy: a task in an isolated worktree is
		// auto-allowed (once); any other task blocks until the user answers.
		isolated := func(id model.ID) bool {
			if eng == nil {
				return false
			}
			t, ok := eng.Get(id)
			return ok && t.Worktree != ""
		}
		var err error
		eng, err = tasks.New(tasks.Deps{
			Agents: s.Agents, Worktrees: s.Worktrees, Sessions: s.Sessions, Projects: s.Projects, Bus: s.Bus,
			Runner:   acp.Runner{Fallback: tasks.ExecRunner{}, Output: s.Output, Bus: s.Bus, Isolated: isolated}, // agy/opencode/grok headless runs go over ACP
			RelayExe: s.RelayExe,
			Config:   tasks.Config{DefaultAutoSendS: defaultAutoSendS},
		})
		if err != nil {
			return nil, fmt.Errorf("open tasks: %w", err)
		}
		s.Tasks = eng
		s.closers = append(s.closers, eng.Close)
	}
	if s.Extensions == nil {
		mgr := exthost.New(exthost.Deps{
			Projects: s.Projects, Agents: s.Agents, Sessions: s.Sessions, Tasks: s.Tasks,
			Artifacts: s.Artifacts, Bus: s.Bus, UI: s.UI,
		})
		rc := rootcause.New()
		sk := skills.New()
		for _, e := range []extapi.Extension{design.New(), council.New(), rc, sk} {
			if err := mgr.Register(e); err != nil {
				log.Printf("cc-engine: extension %s: %v", e.Manifest().ID, err)
			}
		}
		s.Extensions = mgr
		s.PluginArgs = sk.PluginArgs
		s.StopDecision = func(session model.ID) (bool, string) { return rc.StopDecision(session) }
		s.closers = append(s.closers, mgr.Close)
	}
	return s, nil
}

// Start runs the background loops of the wired services (extension hook
// fan-out) until ctx ends.
func (s *Services) Start(ctx context.Context) {
	if st, ok := s.Extensions.(interface{ Start(context.Context) }); ok {
		st.Start(ctx)
	}
}
