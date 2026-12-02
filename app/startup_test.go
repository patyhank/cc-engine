package app

import (
	"testing"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

func infos(installed ...model.AgentID) []extapi.AgentInfo {
	var out []extapi.AgentInfo
	for _, a := range model.AllAgents {
		in := false
		for _, i := range installed {
			in = in || i == a
		}
		out = append(out, extapi.AgentInfo{ID: a, Installed: in})
	}
	return out
}

func TestResolveAgent(t *testing.T) {
	all := infos(model.AllAgents...)
	cases := []struct {
		name   string
		p      model.Project
		global model.AgentID
		infos  []extapi.AgentInfo
		want   model.AgentID
	}{
		{"claude by default", model.Project{}, "", all, model.AgentClaude},
		{"global wins over claude", model.Project{}, model.AgentCodex, all, model.AgentCodex},
		{"project overrides global", model.Project{DefaultAgent: model.AgentAgy}, model.AgentCodex, all, model.AgentAgy},
		{"uninstalled preference falls back to first installed", model.Project{DefaultAgent: model.AgentAgy}, "", infos(model.AgentCodex, model.AgentGrok), model.AgentCodex},
		{"nothing installed keeps the preference", model.Project{}, model.AgentGrok, infos(), model.AgentGrok},
		{"no info keeps the preference", model.Project{DefaultAgent: model.AgentOpenCode}, "", nil, model.AgentOpenCode},
	}
	for _, c := range cases {
		if got := resolveAgent(c.p, c.global, c.infos); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

func TestResolveModel(t *testing.T) {
	p := model.Project{DefaultAgent: model.AgentCodex, DefaultModel: "gpt-x"}
	if got := resolveModel(p, model.AgentCodex); got != "gpt-x" {
		t.Errorf("own agent: %q", got)
	}
	if got := resolveModel(p, model.AgentClaude); got != "" {
		t.Errorf("fallback agent must not inherit the model: %q", got)
	}
}

func TestStartupProject(t *testing.T) {
	f := []model.Folder{{Path: "x"}}
	a := model.Project{ID: "a", Folders: f}
	b := model.Project{ID: "b", Folders: f}
	empty := model.Project{ID: "c"}
	if p, ok := startupProject([]model.Project{a, b}, "b"); !ok || p.ID != "b" {
		t.Errorf("last project: %v %v", p.ID, ok)
	}
	if p, ok := startupProject([]model.Project{empty, a}, "gone"); !ok || p.ID != "a" {
		t.Errorf("fallback to first usable: %v %v", p.ID, ok)
	}
	if _, ok := startupProject(nil, ""); ok {
		t.Error("no projects must report not ok")
	}
}

func TestEnsureScratch(t *testing.T) {
	svc, _ := newTestServices(t)
	dir := scratchDir()
	p, err := ensureScratch(svc.Projects, dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != scratchName || len(p.Folders) != 1 {
		t.Fatalf("scratch project: %+v", p)
	}
	q, err := ensureScratch(svc.Projects, dir)
	if err != nil || q.ID != p.ID || len(svc.Projects.List()) != 1 {
		t.Fatalf("second call must reuse the project: %v %v", q.ID, err)
	}
}

func TestInstalledAgents(t *testing.T) {
	got := installedAgents(infos(model.AgentGrok, model.AgentClaude))
	if len(got) != 2 || got[0] != model.AgentClaude || got[1] != model.AgentGrok {
		t.Errorf("display order of installed: %v", got)
	}
	if len(installedAgents(nil)) != len(model.AllAgents) {
		t.Error("no info lists every agent")
	}
}

func TestIconsParse(t *testing.T) {
	for _, n := range []string{"plus", "folder", "git-branch", "box", "asterisk"} {
		if svgIcon(n) == nil {
			t.Errorf("icon %s missing or unparsable", n)
		}
	}
	for _, a := range model.AllAgents {
		if svgIcon(agentIcon(a)) == nil {
			t.Errorf("agent icon for %s", a)
		}
	}
}
