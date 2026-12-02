package app

import (
	"context"

	"github.com/patyhank/cc-engine/internal/agents"
	"github.com/patyhank/cc-engine/pkg/model"
)

// modelLister is implemented by internal/agents.Service.
type modelLister interface {
	ModelList(ctx context.Context, id model.AgentID, dir string) ([]agents.ModelInfo, error)
}

// modelChoice is one entry of a model dropdown: Label is what the select
// shows (name plus the exact id), ID what is stored / passed to --model
// ("" = the agent's default).
type modelChoice struct{ ID, Label string }

func modelKey(agent model.AgentID, dir string) string { return string(agent) + "|" + dir }

// loadModels fetches (once) the rich model list of an agent; dir is the
// project folder whose settings may change claude's default.
func (g *gui) loadModels(agent model.AgentID, dir string) {
	k := modelKey(agent, dir)
	if _, ok := g.models[k]; ok {
		return
	}
	g.models[k] = nil
	go func() {
		var ms []agents.ModelInfo
		if ml, ok := g.svc.Agents.(modelLister); ok {
			ms, _ = ml.ModelList(context.Background(), agent, dir)
		} else {
			ids, _ := g.svc.Agents.Models(context.Background(), agent)
			for _, id := range ids {
				ms = append(ms, agents.ModelInfo{ID: id, Label: id})
			}
		}
		g.post(func() { g.models[k] = ms })
	}()
}

func infoLabel(m agents.ModelInfo) string {
	if m.Detail != "" && m.Detail != m.Label {
		return m.Label + " · " + m.Detail
	}
	return m.Label
}

// modelChoices builds the dropdown entries: the default first, as
// "預設（Claude Opus 5.5）". An ACP tab prefers the models its session
// reported. extra is a model id to include even when the list lacks it.
func (g *gui) modelChoices(agent model.AgentID, dir string, sid model.ID, extra string) []modelChoice {
	live := ""
	if sid != "" && extra == "" {
		live = g.svc.Sessions.LiveModel(sid)
	}
	g.loadModels(agent, dir)
	list := g.models[modelKey(agent, dir)]
	if sid != "" && agent.UsesACP() {
		if as := g.svc.Sessions.ACPSession(sid); as != nil {
			if st := as.State(); len(st.Models) > 0 {
				list = nil
				for _, m := range st.Models {
					name := m.Name
					if name == "" {
						name = m.ID
					}
					list = append(list, agents.ModelInfo{ID: m.ID, Label: name, Detail: m.ID, Default: m.ID == st.Model})
				}
			}
		}
	}
	return buildChoices(list, extra, live)
}

// buildChoices: the default entry names the model the session really runs
// (live, from the agent's statusLine) when known, else the default marked in
// the agent's settings, else is just "預設" (no guess).
func buildChoices(list []agents.ModelInfo, extra, live string) []modelChoice {
	def := defaultModelLabel
	for _, m := range list {
		if m.Default {
			def = defaultModelLabel + "（" + m.Label + "）"
		}
	}
	if live != "" {
		def = defaultModelLabel + "（" + live + "）"
	}
	cs := []modelChoice{{"", def}}
	seen := map[string]bool{}
	for _, m := range list {
		seen[m.ID] = true
		cs = append(cs, modelChoice{m.ID, infoLabel(m)})
	}
	if extra != "" && !seen[extra] {
		mi := agents.ResolveClaudeModel(extra)
		if mi.Detail == "" {
			mi.Label = extra
		}
		cs = append(cs, modelChoice{extra, infoLabel(mi)})
	}
	return cs
}

func choiceLabels(cs []modelChoice) []string {
	r := make([]string, len(cs))
	for i, c := range cs {
		r[i] = c.Label
	}
	return r
}

// choiceLabel maps a stored value (a label, an id, or "") to the label to
// show; unknown values fall back to the default entry.
func choiceLabel(cs []modelChoice, v string) string {
	for _, c := range cs {
		if c.Label == v {
			return v
		}
	}
	for _, c := range cs {
		if c.ID == v && v != "" {
			return c.Label
		}
	}
	return cs[0].Label
}

// choiceID maps a shown label back to the model id ("" = default).
func choiceID(cs []modelChoice, label string) string {
	for _, c := range cs {
		if c.Label == label {
			return c.ID
		}
	}
	return ""
}
