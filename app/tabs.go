package app

import (
	"sort"

	"github.com/patyhank/cc-engine/pkg/model"
)

// tabGroup is the run of tabs of one project in the title bar, preceded by a
// project label chip.
type tabGroup struct {
	Project model.Project
	Tabs    []model.Session
}

// groupTabs groups sessions by project. Groups follow the order of projects;
// a project that no longer exists is still shown under its ID. The active
// project is included even when it has no tabs yet, so its chip is visible.
// Tabs inside a group are ordered by creation time.
func groupTabs(sessions []model.Session, projects []model.Project, active model.ID) []tabGroup {
	byProject := map[model.ID][]model.Session{}
	for _, s := range sessions {
		byProject[s.Project] = append(byProject[s.Project], s)
	}
	var groups []tabGroup
	seen := map[model.ID]bool{}
	add := func(p model.Project) {
		seen[p.ID] = true
		tabs := byProject[p.ID]
		if len(tabs) == 0 && p.ID != active {
			return
		}
		sort.SliceStable(tabs, func(i, j int) bool { return tabs[i].Created.Before(tabs[j].Created) })
		groups = append(groups, tabGroup{Project: p, Tabs: tabs})
	}
	for _, p := range projects {
		add(p)
	}
	// Orphans (deleted project), in a stable order.
	var orphans []model.ID
	for id := range byProject {
		if !seen[id] {
			orphans = append(orphans, id)
		}
	}
	sort.Slice(orphans, func(i, j int) bool { return orphans[i] < orphans[j] })
	for _, id := range orphans {
		name := string(id)
		if name == "" {
			name = "(無專案)"
		}
		add(model.Project{ID: id, Name: name})
	}
	return groups
}

// flatTabs returns the session IDs in title-bar order.
func flatTabs(groups []tabGroup) []model.ID {
	var ids []model.ID
	for _, g := range groups {
		for _, t := range g.Tabs {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

// cycleTab returns the tab delta steps from current (wrapping). With no
// current tab it returns the first (delta>0) or last one.
func cycleTab(order []model.ID, current model.ID, delta int) model.ID {
	if len(order) == 0 {
		return ""
	}
	for i, id := range order {
		if id == current {
			n := len(order)
			return order[((i+delta)%n+n)%n]
		}
	}
	if delta < 0 {
		return order[len(order)-1]
	}
	return order[0]
}

// stateDot is the glyph and meaning shown on a tab for a session state.
func stateLabel(st model.SessionState) string {
	switch st {
	case model.StateWorking:
		return "執行中"
	case model.StateBlocked:
		return "等待你"
	case model.StateDone:
		return "完成"
	case model.StateError:
		return "錯誤"
	default:
		return "閒置"
	}
}
