package app

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// uiState is the small amount of GUI state kept in ~/.cce/ui.json.
type uiState struct {
	DefaultAgent model.AgentID `json:"defaultAgent,omitempty"` // global default agent (empty: claude)
	LastProject  model.ID      `json:"lastProject,omitempty"`
	UIScale      int           `json:"uiScale,omitempty"`   // percent, 80-200 (0 = 100)
	TermScale    int           `json:"termScale,omitempty"` // terminal font
	OutScale     int           `json:"outScale,omitempty"`  // output pane text
	// ShowTranscript shows the structured transcript pane above a native terminal (default off:
	// the terminal fills the whole center area).
	ShowTranscript bool `json:"showTranscript,omitempty"`
	// NoRestoreTabs turns off 啟動時恢復分頁 (default: tabs of the last run come back).
	NoRestoreTabs bool `json:"noRestoreTabs,omitempty"`
}

func uiStatePath() string { return filepath.Join(paths.Home(), "ui.json") }

func loadUIState() uiState {
	var s uiState
	if b, err := os.ReadFile(uiStatePath()); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func (s uiState) save() {
	b, _ := json.MarshalIndent(s, "", "  ")
	tmp := uiStatePath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, uiStatePath())
	}
}

// resolveAgent picks the agent a new tab opens with: the project's default,
// else the global default, else Claude Code; and only an installed one (the
// preferred agent when installed, else the first installed agent in display
// order). With no install information (infos empty) the preference stands.
func resolveAgent(p model.Project, global model.AgentID, infos []extapi.AgentInfo) model.AgentID {
	pref := model.AgentClaude
	switch {
	case p.DefaultAgent != "":
		pref = p.DefaultAgent
	case global != "":
		pref = global
	}
	if len(infos) == 0 {
		return pref
	}
	installed := map[model.AgentID]bool{}
	for _, i := range infos {
		if i.Installed {
			installed[i.ID] = true
		}
	}
	if installed[pref] {
		return pref
	}
	for _, a := range model.AllAgents {
		if installed[a] {
			return a
		}
	}
	return pref
}

// resolveModel is the default model for a new tab of the project, only when
// the resolved agent is the project's own default agent (a model name of one
// agent means nothing to another).
func resolveModel(p model.Project, agent model.AgentID) string {
	if p.DefaultModel != "" && (p.DefaultAgent == agent || p.DefaultAgent == "" && agent == model.AgentClaude) {
		return p.DefaultModel
	}
	return ""
}

// startupProject decides which project the window opens into: the last active
// one when it still exists, else the first; ok is false when there is none
// (the caller then creates the scratch project).
func startupProject(projects []model.Project, last model.ID) (model.Project, bool) {
	for _, p := range projects {
		if p.ID == last && len(p.Folders) > 0 {
			return p, true
		}
	}
	for _, p := range projects {
		if len(p.Folders) > 0 {
			return p, true
		}
	}
	return model.Project{}, false
}

// scratchName is the project created on first launch so typing works with no
// setup.
const scratchName = "Scratch"

// ensureScratch returns the scratch project (dir under ~/.cce), creating the
// directory and the project when needed.
func ensureScratch(ps core.Projects, dir string) (model.Project, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return model.Project{}, err
	}
	if p, ok := ps.ForPath(dir); ok {
		return p, nil
	}
	return ps.Create(scratchName, dir)
}

func scratchDir() string { return filepath.Join(paths.Home(), "scratch") }

// agentLabels are the display names of the installed agents (all agents when
// install information is missing), in display order.
func installedAgents(infos []extapi.AgentInfo) []model.AgentID {
	var out []model.AgentID
	for _, a := range model.AllAgents {
		if len(infos) == 0 {
			out = append(out, a)
			continue
		}
		for _, i := range infos {
			if i.ID == a && i.Installed {
				out = append(out, a)
			}
		}
	}
	return out
}
