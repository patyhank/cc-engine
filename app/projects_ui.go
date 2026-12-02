package app

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Project management UI: project settings, preferences, rename, new project
// and the project browser. State lives in gui.pj; the store is core.Projects
// (the real store also offers Touch and SetDefaults).

type projectsUI struct {
	set    projectSettings
	prefs  prefsDialog
	ren    renameDialog
	newp   newProjectDialog
	browse projectBrowser
}

// projectSettings is the 專案設定 dialog: name, folders and default agent /
// model of one project.
type projectSettings struct {
	open  bool
	id    model.ID
	name  string
	agent string // followGlobalLabel = follow global
	model string
	err   string
}

// prefsDialog is the 偏好設定 dialog: global default agent and scales.
type prefsDialog struct {
	open                   bool
	global                 string
	uiPct, termPct, outPct string
	restore                bool // 啟動時恢復分頁
}

type renameDialog struct {
	open bool
	id   model.ID
	name string
	err  string
}

type newProjectDialog struct {
	open    bool
	name    string
	folders []string
	cur     model.ID // tab to replace when still fresh (open-folder flow)
	err     string
}

type projectBrowser struct {
	open     bool
	filter   string
	renaming model.ID
	renText  string
	deleting model.ID
	err      string
}

const followGlobalLabel = "跟隨全域設定"

// projectToucher and projectDefaulter are implemented by the real store.
type projectToucher interface {
	Touch(id model.ID) (model.Project, error)
}

type projectDefaulter interface {
	SetDefaults(id model.ID, agent model.AgentID, mdl string) (model.Project, error)
}

func (g *gui) touchProject(id model.ID) {
	if t, ok := g.svc.Projects.(projectToucher); ok && id != "" {
		_, _ = t.Touch(id)
	}
}

// openProject switches to a saved project, opening its default agent when it
// has no tab yet (this puts it back in the tab strip).
func (g *gui) openProject(id model.ID) {
	if _, ok := g.svc.Projects.Get(id); !ok {
		return
	}
	g.switchProject(id)
	if !g.projectHasTab(id) {
		g.launch(tabSpec{project: id})
	}
}

// deleteProject removes a project from cc-engine only (never any files):
// its tabs close and, when it was active, another project takes over.
func (g *gui) deleteProject(id model.ID) {
	for _, s := range g.svc.Sessions.List() {
		if s.Project == id {
			g.closeTab(s.ID)
		}
	}
	if err := g.svc.Projects.Delete(id); err != nil {
		g.toast = "無法刪除專案: " + err.Error()
		return
	}
	if g.activeProject == id {
		g.activeProject = ""
		if g.st.LastProject == id {
			g.st.LastProject = ""
		}
		rest := sortedByRecent(g.svc.Projects.List())
		p, ok := startupProject(rest, "")
		if !ok {
			var err error
			if p, err = ensureScratch(g.svc.Projects, scratchDir()); err != nil {
				g.toast = "無法建立 Scratch 專案: " + err.Error()
				return
			}
		}
		g.switchProject(p.ID)
	}
	g.toast = "已從 CC Engine 移除專案 (資料夾不受影響)"
}

// ---------------------------------------------------------------- pure helpers

func lastUsed(p model.Project) time.Time {
	if !p.LastOpened.IsZero() {
		return p.LastOpened
	}
	return p.Created
}

// sortedByRecent orders projects by last opened, newest first (name breaks ties).
func sortedByRecent(ps []model.Project) []model.Project {
	out := append([]model.Project(nil), ps...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := lastUsed(out[i]), lastUsed(out[j])
		if !a.Equal(b) {
			return a.After(b)
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// filterProjects keeps projects whose name or a folder path contains every
// word of q (case-insensitive).
func filterProjects(ps []model.Project, q string) []model.Project {
	words := strings.Fields(strings.ToLower(q))
	if len(words) == 0 {
		return ps
	}
	var out []model.Project
	for _, p := range ps {
		hay := strings.ToLower(p.Name)
		for _, f := range p.Folders {
			hay += "\n" + strings.ToLower(f.Path)
		}
		ok := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, p)
		}
	}
	return out
}

// ago renders how long ago t was, for the project browser.
func ago(now, t time.Time) string {
	if t.IsZero() {
		return "尚未開啟"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "剛剛"
	case d < time.Hour:
		return fmt.Sprintf("%d 分鐘前", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小時前", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%d 天前", int(d.Hours()/24))
	}
	return t.Format("2006-01-02")
}

func renameError(err error) string {
	switch {
	case err == nil:
		return ""
	case strings.Contains(err.Error(), "name is empty"):
		return "名稱不能是空的"
	case strings.Contains(err.Error(), "name already used"):
		return "已有其他專案使用這個名稱"
	}
	return err.Error()
}

func (g *gui) tabCounts() map[model.ID]int {
	n := map[model.ID]int{}
	for _, s := range g.svc.Sessions.List() {
		n[s.Project]++
	}
	return n
}

func (g *gui) agentLabel(p model.Project) string {
	if p.DefaultAgent == "" {
		return "跟隨全域"
	}
	return agentNames[p.DefaultAgent]
}

// dialogFrame is the shared shell of the dialogs: a title row, a body that
// scrolls when it would not fit the window (also at 150% scale), and a button row.
func (g *gui) dialogFrame(c *ui.Context, ico, title string, width float32, body func(), buttons func()) {
	ui.Column(c).Padding(16).Gap(10).Width(z(width)).MaxWidthPercent(94).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			icon(c, ico, 18, colAccent)
			ui.Text(c, title).FontSize(z(18)).Bold()
		})
		ui.Scroll(c).MaxHeightPercent(68).Gap(10).Children(body)
		if buttons != nil {
			ui.Row(c).Gap(8).Justify(ui.End).Children(buttons)
		}
	})
}

func formField(c *ui.Context, label string, labelW float32, body func()) {
	ui.Row(c.Key(label)).Gap(10).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).Width(z(labelW)).TextColor(colMuted)
		body()
	})
}

func (g *gui) folderRow(c *ui.Context, key string, path string, tag string, canRemove bool, remove func()) {
	ui.Row(c.Key("fr-"+key)).Gap(6).AlignItems(ui.Center).Padding(2, 6).Background(colSurface).Radius(4).Children(func() {
		icon(c, "folder", 14, colMuted)
		ui.Text(c, path).Grow(1).TextColor(colText).FontSize(z(12)).Ellipsis("…")
		if tag != "" {
			ui.Text(c, tag).TextColor(colDim).FontSize(z(11))
		}
		if canRemove && g.iconBtn(c, "fx-"+key, "x", "移除這個資料夾 (不會刪除檔案)", colMuted).Clicked() {
			remove()
		}
	})
}

// ---------------------------------------------------------------- project settings

func (g *gui) openProjectSettings() {
	g.editProject(g.activeProject)
}

func (g *gui) editProject(id model.ID) {
	p, ok := g.svc.Projects.Get(id)
	if !ok {
		g.toast = "請先選擇專案"
		return
	}
	d := projectSettings{open: true, id: p.ID, name: p.Name, agent: followGlobalLabel, model: defaultModelLabel}
	if p.DefaultAgent != "" {
		d.agent = agentNames[p.DefaultAgent]
	}
	if p.DefaultModel != "" {
		d.model = p.DefaultModel
	}
	g.pj.set = d
	g.pj.browse.open = false
	go g.refreshAgents()
	g.invalidate()
}

func (g *gui) saveProjectSettings() {
	d := &g.pj.set
	p, ok := g.svc.Projects.Get(d.id)
	if !ok {
		d.open = false
		return
	}
	if strings.TrimSpace(d.name) != p.Name {
		if _, err := g.svc.Projects.Rename(d.id, d.name); err != nil {
			d.err = renameError(err)
			return
		}
	}
	var agent model.AgentID
	for _, a := range model.AllAgents {
		if agentNames[a] == d.agent {
			agent = a
		}
	}
	mdl := ""
	if agent != "" {
		mdl = choiceID(g.modelChoices(agent, "", "", ""), d.model)
	}
	if pd, ok := g.svc.Projects.(projectDefaulter); ok {
		if _, err := pd.SetDefaults(d.id, agent, mdl); err != nil {
			d.err = "無法儲存專案設定: " + err.Error()
			return
		}
	}
	d.open = false
	g.toast = "已儲存專案設定"
}

func (g *gui) projectSettingsModal(c *ui.Context) {
	d := &g.pj.set
	ui.Modal(c, &d.open, func() {
		p, ok := g.svc.Projects.Get(d.id)
		if !ok {
			d.open = false
			return
		}
		alabels := []string{followGlobalLabel}
		for _, a := range installedAgents(g.agents) {
			alabels = append(alabels, agentNames[a])
		}
		if !contains(alabels, d.agent) {
			alabels = append(alabels, d.agent)
		}
		mchoices := []modelChoice{{"", defaultModelLabel}}
		for _, a := range model.AllAgents {
			if agentNames[a] == d.agent {
				mchoices = g.modelChoices(a, "", "", p.DefaultModel)
			}
		}
		mlabels := choiceLabels(mchoices)
		d.model = choiceLabel(mchoices, d.model)
		g.dialogFrame(c, "settings", "專案設定", 520, func() {
			formField(c, "名稱", 72, func() {
				ui.TextInput(c, &d.name).Grow(1).Placeholder("專案名稱").OnSubmit(g.saveProjectSettings)
			})
			ui.Text(c, "資料夾").TextColor(colMuted)
			for i, f := range p.Folders {
				tag := ""
				if i == 0 {
					tag = "預設"
				}
				path := f.Path
				g.folderRow(c, path, path, tag, len(p.Folders) > 1, func() {
					if _, err := g.svc.Projects.RemoveFolder(d.id, path); err != nil {
						d.err = "無法移除資料夾: " + err.Error()
					}
				})
			}
			if ui.Button(c, "加入資料夾…").Clicked() {
				g.pickFolder("加入資料夾", func(path string) { g.addFolder(d.id, path) })
			}
			ui.Text(c, "資料夾的新增與移除會立即套用,只改變專案內容,不會動到磁碟上的檔案。").TextColor(colDim).FontSize(z(12))
			ui.Divider(c)
			formField(c, "預設 Agent", 72, func() { ui.Select(c, &d.agent, alabels).Grow(1) })
			formField(c, "預設模型", 72, func() { ui.Select(c, &d.model, mlabels).Grow(1).Disabled(d.agent == followGlobalLabel) })
			ui.Text(c, "新分頁 (+ 與 Ctrl+Shift+T) 會用專案的預設 Agent,沒有設定時用全域預設 (偏好設定)。").TextColor(colDim).FontSize(z(12))
			if d.err != "" {
				ui.Text(c, d.err).TextColor(colErr)
			}
		}, func() {
			if ui.Button(c, "取消").Clicked() {
				d.open = false
			}
			if ui.PrimaryButton(c, "儲存").Clicked() {
				g.saveProjectSettings()
			}
		})
	})
}

// ---------------------------------------------------------------- preferences

func (g *gui) openPrefs() {
	g.pj.prefs = prefsDialog{open: true,
		global: agentNames[resolveAgent(model.Project{}, g.st.DefaultAgent, g.agents)],
		uiPct:  pctLabel(g.st.UIScale), termPct: pctLabel(g.st.TermScale), outPct: pctLabel(g.st.OutScale), restore: !g.st.NoRestoreTabs}
	go g.refreshAgents()
	g.invalidate()
}

func (g *gui) savePrefs() {
	d := &g.pj.prefs
	for _, a := range model.AllAgents {
		if agentNames[a] == d.global {
			g.st.DefaultAgent = a
		}
	}
	g.st.UIScale, g.st.TermScale, g.st.OutScale = parsePct(d.uiPct), parsePct(d.termPct), parsePct(d.outPct)
	g.st.NoRestoreTabs = !d.restore
	g.st.save()
	g.applyScale()
	d.open = false
	g.toast = "已儲存偏好設定"
}

func (g *gui) prefsModal(c *ui.Context) {
	d := &g.pj.prefs
	ui.Modal(c, &d.open, func() {
		var glabels []string
		for _, a := range installedAgents(g.agents) {
			glabels = append(glabels, agentNames[a])
		}
		if len(glabels) == 0 {
			glabels = []string{agentNames[model.AgentClaude]}
		}
		if !contains(glabels, d.global) {
			d.global = glabels[0]
		}
		pl := pctLabels()
		g.dialogFrame(c, "settings", "偏好設定", 440, func() {
			formField(c, "全域預設 Agent", 120, func() { ui.Select(c, &d.global, glabels).Grow(1) })
			ui.Text(c, "專案沒有設定預設 Agent 時,新分頁用這個。").TextColor(colDim).FontSize(z(12))
			ui.Divider(c)
			formField(c, "介面縮放", 120, func() { ui.Select(c, &d.uiPct, pl).Grow(1) })
			formField(c, "終端機字級", 120, func() { ui.Select(c, &d.termPct, pl).Grow(1) })
			formField(c, "輸出文字", 120, func() { ui.Select(c, &d.outPct, pl).Grow(1) })
			ui.Text(c, "介面縮放: Ctrl+= / Ctrl+- / Ctrl+0 (任何焦點都有效,含終端機與面板)。").TextColor(colDim).FontSize(z(12))
			ui.Divider(c)
			ui.Checkbox(c, &d.restore, "啟動時恢復分頁")
			ui.Text(c, "關閉視窗時 Agent 會結束;重開後分頁會回來並接回原本的對話 (只有目前分頁立刻啟動,其他分頁按任意鍵才開始)。").TextColor(colDim).FontSize(z(12))
		}, func() {
			if ui.Button(c, "取消").Clicked() {
				d.open = false
			}
			if ui.PrimaryButton(c, "儲存").Clicked() {
				g.savePrefs()
			}
		})
	})
}

// ---------------------------------------------------------------- rename

func (g *gui) openRename(id model.ID) {
	p, ok := g.svc.Projects.Get(id)
	if !ok {
		return
	}
	g.pj.ren = renameDialog{open: true, id: id, name: p.Name}
	g.invalidate()
}

func (g *gui) doRename() {
	d := &g.pj.ren
	if _, err := g.svc.Projects.Rename(d.id, d.name); err != nil {
		d.err = renameError(err)
		return
	}
	d.open = false
	g.toast = "已重新命名專案"
}

func (g *gui) renameModal(c *ui.Context) {
	d := &g.pj.ren
	ui.Modal(c, &d.open, func() {
		g.dialogFrame(c, "pencil", "重新命名專案", 380, func() {
			ui.TextInput(c, &d.name).Grow(1).Placeholder("專案名稱").AutoFocus().OnSubmit(g.doRename)
			if d.err != "" {
				ui.Text(c, d.err).TextColor(colErr)
			}
		}, func() {
			if ui.Button(c, "取消").Clicked() {
				d.open = false
			}
			if ui.PrimaryButton(c, "確定").Clicked() {
				g.doRename()
			}
		})
	})
}

// ---------------------------------------------------------------- new project

// openNewProject opens the create dialog; cur is the tab the new project's
// first agent may replace when it is still fresh ("" = open a new tab).
func (g *gui) openNewProject(name string, folders []string, cur model.ID) {
	g.pj.newp = newProjectDialog{open: true, name: name, folders: folders, cur: cur}
	g.pj.browse.open = false
	g.invalidate()
}

func (g *gui) createProject() {
	d := &g.pj.newp
	if len(d.folders) == 0 {
		d.err = "至少要加入一個資料夾"
		return
	}
	p, err := g.svc.Projects.Create(d.name, d.folders...)
	if err != nil {
		d.err = "無法建立專案: " + err.Error()
		return
	}
	d.open = false
	g.switchProject(p.ID)
	g.respawnIn(d.cur, tabSpec{project: p.ID})
}

func (g *gui) newProjectModal(c *ui.Context) {
	d := &g.pj.newp
	ui.Modal(c, &d.open, func() {
		g.dialogFrame(c, "folder-open", "新增專案", 520, func() {
			formField(c, "名稱", 72, func() {
				ui.TextInput(c, &d.name).Grow(1).Placeholder("例如: konjac-bot").AutoFocus()
			})
			ui.Text(c, "資料夾 (第一個是預設工作資料夾)").TextColor(colMuted)
			for i, f := range d.folders {
				i := i
				g.folderRow(c, f, f, "", true, func() { d.folders = append(d.folders[:i:i], d.folders[i+1:]...) })
			}
			if ui.Button(c, "加入資料夾…").Clicked() {
				g.pickFolder("加入資料夾", func(path string) {
					for _, f := range d.folders {
						if strings.EqualFold(f, path) {
							return
						}
					}
					d.folders = append(d.folders, path)
					if strings.TrimSpace(d.name) == "" {
						d.name = filepath.Base(path)
					}
				})
			}
			if d.err != "" {
				ui.Text(c, d.err).TextColor(colErr)
			}
		}, func() {
			if ui.Button(c, "取消").Clicked() {
				d.open = false
			}
			if ui.PrimaryButton(c, "建立並開啟").Clicked() {
				g.createProject()
			}
		})
	})
}

// ---------------------------------------------------------------- project browser

func (g *gui) openBrowser() {
	g.pj.browse = projectBrowser{open: true}
	g.invalidate()
}

func (g *gui) browserModal(c *ui.Context) {
	d := &g.pj.browse
	ui.Modal(c, &d.open, func() {
		all := sortedByRecent(g.svc.Projects.List())
		shown := filterProjects(all, d.filter)
		counts := g.tabCounts()
		now := time.Now()
		g.dialogFrame(c, "folder", "專案", 680, func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				icon(c, "search", 14, colMuted)
				ui.TextInput(c, &d.filter).Grow(1).Placeholder("搜尋專案名稱或資料夾路徑").AutoFocus()
			})
			if len(shown) == 0 {
				txt := "還沒有專案。按下「新增專案」開始。"
				if len(all) > 0 {
					txt = "沒有符合的專案。"
				}
				ui.Text(c, txt).TextColor(colMuted)
			}
			for _, p := range shown {
				g.browserRow(c, p, counts[p.ID], now)
			}
			if d.err != "" {
				ui.Text(c, d.err).TextColor(colErr)
			}
		}, func() {
			if ui.Button(c, "新增專案…").Clicked() {
				g.openNewProject("", nil, "")
			}
			ui.Row(c).Grow(1)
			if ui.Button(c, "關閉").Clicked() {
				d.open = false
			}
		})
	})
}

func (g *gui) browserRow(c *ui.Context, p model.Project, tabs int, now time.Time) {
	d := &g.pj.browse
	id := p.ID
	k := string(id)
	active := id == g.activeProject
	bg := colSurface
	ui.Column(c.Key("pb-"+k)).Padding(8, 10).Gap(4).Radius(6).Background(bg).Border(1, colLine).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if d.renaming == id {
				ui.TextInput(c.Key("rn-"+k), &d.renText).Grow(1).AutoFocus().OnSubmit(func() { g.browserRename(id) })
				if ui.PrimaryButton(c.Key("rn-ok-"+k), "儲存").Clicked() {
					g.browserRename(id)
				}
				if ui.Button(c.Key("rn-no-"+k), "取消").Clicked() {
					d.renaming = ""
				}
				return
			}
			col := colText
			if active {
				col = colAccent
			}
			ui.Text(c, p.Name).Bold().TextColor(col)
			if active {
				ui.Text(c, "目前").TextColor(colAccent).FontSize(z(11))
			}
			ui.Row(c).Grow(1)
			ui.Text(c, ago(now, lastUsed(p))).TextColor(colDim).FontSize(z(12))
		})
		for i, f := range p.Folders {
			if i == 4 {
				ui.Text(c, fmt.Sprintf("… 另外 %d 個資料夾", len(p.Folders)-4)).TextColor(colDim).FontSize(z(12))
				break
			}
			ui.Text(c, f.Path).TextColor(colMuted).FontSize(z(12)).Ellipsis("…")
		}
		state := "沒有開啟的分頁"
		if tabs > 0 {
			state = fmt.Sprintf("%d 個分頁開啟中", tabs)
		}
		ui.Text(c, "預設 Agent: "+g.agentLabel(p)+"  ·  "+state).TextColor(colDim).FontSize(z(12))
		if d.deleting == id {
			msg := "從 CC Engine 移除這個專案? 不會刪除任何檔案。"
			if tabs > 0 {
				msg = fmt.Sprintf("從 CC Engine 移除這個專案並關閉 %d 個分頁? 不會刪除任何檔案。", tabs)
			}
			ui.Text(c, msg).TextColor(colWarn).FontSize(z(12))
			ui.Row(c).Gap(6).Children(func() {
				if ui.PrimaryButton(c.Key("del-ok-"+k), "移除").Clicked() {
					d.deleting = ""
					g.deleteProject(id)
				}
				if ui.Button(c.Key("del-no-"+k), "取消").Clicked() {
					d.deleting = ""
				}
			})
			return
		}
		ui.Row(c).Gap(6).Children(func() {
			if ui.PrimaryButton(c.Key("open-"+k), "開啟").Clicked() {
				d.open = false
				g.openProject(id)
			}
			if ui.Button(c.Key("ren-"+k), "重新命名").Clicked() {
				d.renaming, d.renText, d.deleting, d.err = id, p.Name, "", ""
			}
			if ui.Button(c.Key("edit-"+k), "編輯").Clicked() {
				g.editProject(id)
			}
			if ui.Button(c.Key("del-"+k), "刪除").Clicked() {
				d.deleting, d.renaming = id, ""
			}
		})
	})
}

func (g *gui) browserRename(id model.ID) {
	d := &g.pj.browse
	if _, err := g.svc.Projects.Rename(id, d.renText); err != nil {
		d.err = renameError(err)
		return
	}
	d.renaming, d.err = "", ""
}
