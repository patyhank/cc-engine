package app

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"
	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Windows Terminal "efficiency" palette (docs/AGENTS.md).
var (
	colTerm    = ui.Hex("#0C0C0C")
	colChrome  = ui.Hex("#1C1C1C")
	colPane    = ui.Hex("#141414")
	colSurface = ui.Hex("#202020")
	colFlyout  = ui.Hex("#2B2B2B")
	colLine    = ui.Hex("#2E2E2E")
	colLine2   = ui.Hex("#3D3D3D")
	colText    = ui.Hex("#F3F3F3")
	colMuted   = ui.Hex("#ADADAD")
	colDim     = ui.Hex("#8E8E8E")
	colAccent  = ui.Hex("#60CDFF")
	colWarn    = ui.Hex("#F2C661")
	colOK      = ui.Hex("#6CCB5F")
	colErr     = ui.Hex("#FF99A4")
)

func stateColor(st model.SessionState) ui.Color {
	switch st {
	case model.StateWorking:
		return colAccent
	case model.StateBlocked:
		return colWarn
	case model.StateDone:
		return colOK
	case model.StateError:
		return colErr
	}
	return colDim
}

// newSessionDialog is the state of the New Session dialog (project -> folder
// -> agent + model -> isolated worktree).
type newSessionDialog struct {
	open    bool
	project string // selected labels
	folder  string
	agent   string
	model   string
	isolate bool
	title   string
	prompt  string
	err     string
	busy    bool
}

const defaultModelLabel = "預設"

// gui is the main window.
type gui struct {
	svc *Services
	win *mygo.Window

	mu     sync.Mutex
	posted []func()

	activeProject model.ID
	activeSession model.ID

	outViews      map[model.ID]*mygo.WebView
	splitPct      map[model.ID]*float32
	maxTerm       map[model.ID]bool
	panel         *mygo.WebView
	panelURL      string
	panelTab      int
	panelArtifact model.ID // artifact to preselect in the 成品 tab (ui.openArtifact)
	panelW        float32
	panelOpen     bool

	dlg      newSessionDialog
	models   map[model.AgentID][]string
	agents   []extapi.AgentInfo
	pal      command.State
	menuOpen bool
	toast    string

	fontBusy   bool   // the Chinese font is downloading
	fontStatus string // its progress, shown in the status bar
}

func newGUI(svc *Services) *gui {
	g := &gui{
		svc: svc, outViews: map[model.ID]*mygo.WebView{}, splitPct: map[model.ID]*float32{},
		maxTerm: map[model.ID]bool{}, panelW: 380, panelOpen: true, models: map[model.AgentID][]string{},
	}
	g.pal.Label = "命令面板"
	g.pal.Placeholder = "輸入命令…"
	g.pal.EmptyText = "沒有符合的命令"
	if ps := svc.Projects.List(); len(ps) > 0 {
		g.activeProject = ps[0].ID
	}
	svc.Sessions.onChange = g.invalidate
	svc.UI.attach(g)
	return g
}

func (g *gui) invalidate() {
	if g.win != nil {
		g.win.Invalidate()
	}
}

// post queues fn to run on the UI thread at the start of the next frame.
func (g *gui) post(fn func()) {
	g.mu.Lock()
	g.posted = append(g.posted, fn)
	g.mu.Unlock()
	g.invalidate()
}

func (g *gui) drain() {
	g.mu.Lock()
	q := g.posted
	g.posted = nil
	g.mu.Unlock()
	for _, fn := range q {
		fn()
	}
}

func (g *gui) createWindow() {
	g.win = mygo.NewWindow(mygo.WindowOptions{
		Title:           "cc-engine",
		Width:           1360,
		Height:          860,
		MinWidth:        760,
		MinHeight:       480,
		BackgroundColor: "#1C1C1C",
		TitleBarStyle:   mygo.TitleBarHidden,
		Content:         ui.View(g.view),
	})
	g.win.OnClosed(func() { g.svc.Sessions.CloseAll() })
	go g.refreshAgents()
	if os.Getenv("CCE_DEBUG_AUTOSESSION") != "" {
		go g.debugAutoSession()
	}
	if os.Getenv("CCE_DEBUG_WEB") != "" {
		go g.debugWeb()
	}
}

// debugWeb (CCE_DEBUG_WEB=1) logs what the WebViews show every few seconds:
// URL, the JS errors recorded by mock.js (window.__cceErrors) and, for the
// right panel, the state of an embedded extension iframe. CCE_DEBUG_REVEAL=<view id>
// first selects that extension view in the right panel.
func (g *gui) debugWeb() {
	if v := os.Getenv("CCE_DEBUG_REVEAL"); v != "" {
		time.Sleep(2 * time.Second)
		g.post(func() { g.revealView(v, true) })
	}
	const probe = `(function(){var r={u:location.href,e:window.__cceErrors||[],n:document.body?document.body.innerText.length:-1,h:document.querySelectorAll(".hcard").length,a:document.querySelectorAll(".achip,.arow").length,m:!!(window.mygo&&window.mygo.__mock)};
var f=document.querySelector("iframe");if(f&&f.contentWindow){try{r.fb=!!f.contentWindow.mygo;r.fm=!!(f.contentWindow.mygo&&f.contentWindow.mygo.__mock);r.fl=(f.contentDocument.body.innerText||"").slice(0,80);r.fe=f.contentWindow.__cceErrors||null}catch(x){r.fx=String(x)}}
return JSON.stringify(r)})()`
	for {
		time.Sleep(3 * time.Second)
		done := make(chan map[string]*mygo.WebView, 1)
		g.post(func() {
			m := map[string]*mygo.WebView{}
			for id, v := range g.outViews {
				if v != nil {
					m["output:"+string(id)] = v
				}
			}
			if g.panel != nil {
				m["panel"] = g.panel
			}
			done <- m
		})
		select {
		case m := <-done:
			for name, v := range m {
				res, err := v.Page().Eval(probe)
				log.Printf("cc-engine: web %s: %v err=%v", name, res, err)
			}
		case <-time.After(2 * time.Second):
		}
	}
}

// debugAutoSession opens one session in the first folder of the first
// project (CCE_DEBUG_AUTOSESSION=1), to check the window end to end.
func (g *gui) debugAutoSession() {
	ps := g.svc.Projects.List()
	if len(ps) == 0 || len(ps[0].Folders) == 0 {
		return
	}
	f := ps[0].Folders[0]
	s, err := g.svc.Sessions.Open(context.Background(), core.OpenRequest{
		Project: ps[0].ID, Folder: f.Path, Dir: f.Path, Agent: model.AgentClaude, Title: "debug",
	})
	if err != nil {
		log.Printf("cc-engine: debug session: %v", err)
		return
	}
	g.post(func() { g.activate(s.ID) })
}

func (g *gui) focusWindow() {
	if g.win == nil {
		return
	}
	g.win.Show()
	g.win.Focus()
}

func (g *gui) refreshAgents() {
	l, err := g.svc.Agents.List(context.Background())
	if err != nil {
		return
	}
	g.post(func() { g.agents = l })
}

// ---------------------------------------------------------------- actions

func (g *gui) activate(id model.ID) {
	g.activeSession = id
	if s, ok := g.svc.Sessions.Get(id); ok && s.Project != "" {
		g.activeProject = s.Project
	}
	g.invalidate()
}

func (g *gui) switchProject(id model.ID) {
	g.activeProject = id
	for _, s := range g.svc.Sessions.List() {
		if s.Project == id {
			g.activeSession = s.ID
			break
		}
	}
	g.invalidate()
}

func (g *gui) closeTab(id model.ID) {
	order := flatTabs(groupTabs(g.svc.Sessions.List(), g.svc.Projects.List(), g.activeProject))
	next := cycleTab(order, id, 1)
	g.svc.Sessions.Close(id)
	if v, ok := g.outViews[id]; ok {
		v.Destroy()
		delete(g.outViews, id)
	}
	delete(g.splitPct, id)
	delete(g.maxTerm, id)
	if g.activeSession == id {
		if next == id {
			next = ""
		}
		g.activeSession = next
	}
	g.invalidate()
}

func (g *gui) toggleMaxTerm() {
	if g.activeSession != "" {
		g.maxTerm[g.activeSession] = !g.maxTerm[g.activeSession]
		g.invalidate()
	}
}

// hotkey sees keys before the terminal does.
func (g *gui) hotkey(mods ui.Modifiers, key ui.Key) bool {
	switch {
	case mods == ui.Ctrl|ui.Shift && key == ui.KeyP:
		g.pal.Open = true
	case mods == ui.Ctrl|ui.Shift && key == ui.KeyUp:
		g.toggleMaxTerm()
	case mods == ui.Ctrl|ui.Shift && key == ui.KeyT:
		g.openNewSession("", "")
	case mods == ui.Ctrl && key == ui.KeyTab:
		g.cycle(1)
	case mods == ui.Ctrl|ui.Shift && key == ui.KeyTab:
		g.cycle(-1)
	default:
		return false
	}
	g.invalidate()
	return true
}

func (g *gui) cycle(d int) {
	order := flatTabs(groupTabs(g.svc.Sessions.List(), g.svc.Projects.List(), g.activeProject))
	if id := cycleTab(order, g.activeSession, d); id != "" {
		g.activate(id)
	}
}

func (g *gui) openNewSession(project model.ID, folder string) {
	if project == "" {
		project = g.activeProject
	}
	labels, ids := g.projectLabels()
	g.dlg = newSessionDialog{open: true, agent: agentNames[model.AgentClaude], model: defaultModelLabel}
	for i, id := range ids {
		if id == project {
			g.dlg.project = labels[i]
		}
	}
	if folder != "" {
		g.dlg.folder = folder
	}
	go g.refreshAgents()
	g.invalidate()
}

func (g *gui) projectLabels() ([]string, []model.ID) {
	ps := g.svc.Projects.List()
	count := map[string]int{}
	for _, p := range ps {
		count[p.Name]++
	}
	var labels []string
	var ids []model.ID
	for _, p := range ps {
		l := p.Name
		if count[p.Name] > 1 {
			l = fmt.Sprintf("%s (%s)", p.Name, p.ID)
		}
		labels = append(labels, l)
		ids = append(ids, p.ID)
	}
	return labels, ids
}

func folderLabels(p model.Project) []string {
	count := map[string]int{}
	for _, f := range p.Folders {
		count[folderName(f)]++
	}
	var out []string
	for _, f := range p.Folders {
		l := folderName(f)
		if count[l] > 1 {
			l = f.Path
		}
		out = append(out, l)
	}
	return out
}

func folderName(f model.Folder) string {
	if f.Name != "" {
		return f.Name
	}
	return filepath.Base(f.Path)
}

func (g *gui) pickFolder(title string, then func(path string)) {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: g.win, Title: title, Directory: true})
		if err != nil || len(paths) == 0 {
			return
		}
		g.post(func() { then(paths[0]) })
	}()
}

// openFolder opens a folder: into its existing project, or as a new project.
func (g *gui) openFolder(path string) {
	if p, ok := g.svc.Projects.ForPath(path); ok {
		g.switchProject(p.ID)
		return
	}
	p, err := g.svc.Projects.Create(filepath.Base(path), path)
	if err != nil {
		g.toast = "無法建立專案: " + err.Error()
		return
	}
	g.switchProject(p.ID)
	g.openNewSession(p.ID, "")
}

func (g *gui) addFolder(project model.ID, path string) {
	if _, err := g.svc.Projects.AddFolder(project, path); err != nil {
		g.toast = "無法加入資料夾: " + err.Error()
		return
	}
	g.toast = "已加入資料夾 " + filepath.Base(path)
	g.invalidate()
}

func (g *gui) loadModels(agent model.AgentID) {
	if _, ok := g.models[agent]; ok {
		return
	}
	g.models[agent] = nil
	go func() {
		ms, _ := g.svc.Agents.Models(context.Background(), agent)
		g.post(func() { g.models[agent] = ms })
	}()
}

// createSession runs the New Session dialog's action.
func (g *gui) createSession() {
	d := &g.dlg
	_, pids := g.projectLabels()
	labels, _ := g.projectLabels()
	var proj model.Project
	for i, l := range labels {
		if l == d.project {
			proj, _ = g.svc.Projects.Get(pids[i])
		}
	}
	if proj.ID == "" || len(proj.Folders) == 0 {
		d.err = "請先選擇有資料夾的專案"
		return
	}
	var folder model.Folder
	for i, l := range folderLabels(proj) {
		if l == d.folder {
			folder = proj.Folders[i]
		}
	}
	if folder.Path == "" {
		folder = proj.Folders[0]
	}
	agent := model.AgentClaude
	for _, a := range model.AllAgents {
		if agentNames[a] == d.agent {
			agent = a
		}
	}
	mdl := d.model
	if mdl == defaultModelLabel {
		mdl = ""
	}
	req := core.OpenRequest{
		Project: proj.ID, Folder: folder.Path, Dir: folder.Path, Agent: agent, Model: mdl,
		Title: strings.TrimSpace(d.title), Prompt: strings.TrimSpace(d.prompt),
	}
	isolate := d.isolate && folder.IsGit
	d.busy, d.err = true, ""
	go func() {
		ctx := context.Background()
		if isolate {
			wt, err := g.svc.Worktrees.Create(ctx, core.WorktreeCreate{Repo: folder.Path, Title: req.Title})
			if err != nil {
				g.post(func() { g.dlg.busy, g.dlg.err = false, "建立 worktree 失敗: "+err.Error() })
				return
			}
			req.Dir, req.Worktree, req.Branch = wt.Path, wt.Name, wt.Branch
		}
		s, err := g.svc.Sessions.Open(ctx, req)
		g.post(func() {
			g.dlg.busy = false
			if err != nil {
				g.dlg.err = "無法開啟工作階段: " + err.Error()
				return
			}
			g.dlg.open = false
			g.activate(s.ID)
		})
	}()
}

// ---------------------------------------------------------------- palette

func (g *gui) paletteItems() []command.Item {
	items := []command.Item{
		{ID: "session.new", Title: "新增工作階段…", Detail: "專案 → 資料夾 → Agent", Shortcut: command.Shortcut{Mods: ui.Ctrl | ui.Shift, Key: ui.KeyT}},
		{ID: "folder.open", Title: "開啟資料夾…", Detail: "加入既有專案或建立新專案"},
		{ID: "terminal.max", Title: "最大化 / 還原終端機", Shortcut: command.Shortcut{Mods: ui.Ctrl | ui.Shift, Key: ui.KeyUp}},
		{ID: "panel.toggle", Title: "顯示 / 隱藏右側面板"},
		{ID: "panel.artifacts", Title: "右側面板: 成品"},
		{ID: "panel.tasks", Title: "右側面板: 任務"},
		{ID: "tab.close", Title: "關閉目前分頁", Disabled: g.activeSession == ""},
		{ID: "tab.next", Title: "下一個分頁", Shortcut: command.Shortcut{Mods: ui.Ctrl, Key: ui.KeyTab}},
		{ID: "tab.prev", Title: "上一個分頁", Shortcut: command.Shortcut{Mods: ui.Ctrl | ui.Shift, Key: ui.KeyTab}},
	}
	items = append(items, g.fontItems()...)
	for _, p := range g.svc.Projects.List() {
		items = append(items,
			command.Item{ID: "project.switch:" + string(p.ID), Title: "切換專案: " + p.Name, Keywords: "project"},
			command.Item{ID: "project.addfolder:" + string(p.ID), Title: "加入資料夾到專案「" + p.Name + "」…", Keywords: "folder add"})
	}
	for _, s := range g.svc.Sessions.List() {
		items = append(items, command.Item{ID: "session.focus:" + string(s.ID), Title: "切換分頁: " + s.Title, Detail: stateLabel(s.State)})
	}
	if ex := g.svc.Extensions; ex != nil {
		for _, cmd := range ex.Commands() {
			items = append(items, command.Item{ID: "ext:" + cmd.ID, Title: cmd.Title})
		}
		for _, v := range ex.Views() {
			items = append(items, command.Item{ID: "panel.ext:" + v.Panel.ID, Title: "右側面板: " + v.Panel.Title, Keywords: "extension panel"})
		}
	}
	return items
}

func (g *gui) runCommand(id string) {
	switch {
	case id == "session.new":
		g.openNewSession("", "")
	case id == "folder.open":
		g.pickFolder("開啟資料夾", g.openFolder)
	case id == "terminal.max":
		g.toggleMaxTerm()
	case id == "panel.toggle":
		g.panelOpen = !g.panelOpen
	case id == "panel.artifacts":
		g.panelOpen, g.panelTab = true, 0
	case id == "panel.tasks":
		g.panelOpen, g.panelTab = true, 1
	case id == "tab.close":
		g.closeTab(g.activeSession)
	case id == "tab.next":
		g.cycle(1)
	case id == "tab.prev":
		g.cycle(-1)
	case id == cmdFontCNGet:
		g.downloadCNFont()
	case id == cmdFontCNRemove:
		g.removeCNFont()
	case strings.HasPrefix(id, "project.switch:"):
		g.switchProject(model.ID(strings.TrimPrefix(id, "project.switch:")))
	case strings.HasPrefix(id, "project.addfolder:"):
		pid := model.ID(strings.TrimPrefix(id, "project.addfolder:"))
		g.pickFolder("加入資料夾", func(p string) { g.addFolder(pid, p) })
	case strings.HasPrefix(id, "session.focus:"):
		g.activate(model.ID(strings.TrimPrefix(id, "session.focus:")))
	case strings.HasPrefix(id, "panel.ext:"):
		g.revealView(strings.TrimPrefix(id, "panel.ext:"), true)
	case strings.HasPrefix(id, "ext:"):
		if ex := g.svc.Extensions; ex != nil {
			cc := extapi.CommandContext{Project: g.activeProject, Session: g.activeSession}
			cmd := strings.TrimPrefix(id, "ext:")
			var owner string
			for _, ci := range ex.Commands() {
				if ci.ID == cmd {
					owner = ci.Ext
				}
			}
			go func() {
				if err := ex.RunCommand(context.Background(), cmd, cc); err != nil {
					g.post(func() { g.toast = err.Error() })
					return
				}
				// "<x>.open" commands bring the extension's panel into view.
				if strings.HasSuffix(cmd, ".open") {
					g.post(func() { g.revealOwner(owner) })
				}
			}()
		}
	}
	g.invalidate()
}

// ---------------------------------------------------------------- web views

func (g *gui) outputView(id model.ID) *mygo.WebView {
	if v, ok := g.outViews[id]; ok {
		return v
	}
	v, err := g.win.NewWebView(mygo.WebViewOptions{URL: "/output.html?session=" + string(id), BackgroundColor: "#141414"})
	if err != nil {
		log.Printf("cc-engine: output view: %v", err)
		g.outViews[id] = nil
		return nil
	}
	g.outViews[id] = v
	return v
}

func (g *gui) panelTitles() ([]string, []string) {
	titles := []string{"成品", "任務"}
	views := []string{"artifacts", "tasks"}
	if ex := g.svc.Extensions; ex != nil {
		for _, v := range ex.Views() { // panels first, then tabs
			titles = append(titles, v.Panel.Title)
			views = append(views, "ext:"+v.Panel.ID)
		}
	}
	return titles, views
}

func panelURL(view string, project model.ID) string {
	return "/panel.html?view=" + view + "&project=" + string(project)
}

// revealView selects an extension view in the right panel (opening the
// panel). Tabs are only revealed when asked for explicitly.
func (g *gui) revealView(viewID string, tabsToo bool) {
	ex := g.svc.Extensions
	if ex == nil {
		return
	}
	_, views := g.panelTitles()
	for _, v := range ex.Views() {
		if v.Panel.ID != viewID || (v.Tab && !tabsToo) {
			continue
		}
		for i, id := range views {
			if id == "ext:"+viewID {
				g.panelOpen, g.panelTab = true, i
				g.invalidate()
				return
			}
		}
	}
}

// revealOwner shows the first panel (else tab) of an extension.
func (g *gui) revealOwner(extID string) {
	ex := g.svc.Extensions
	if ex == nil {
		return
	}
	var tab string
	for _, v := range ex.Views() {
		if v.Ext != extID {
			continue
		}
		if !v.Tab {
			g.revealView(v.Panel.ID, false)
			return
		}
		if tab == "" {
			tab = v.Panel.ID
		}
	}
	if tab != "" {
		g.revealView(tab, true)
	}
}

// openArtifact shows an artifact in the 成品 tab of the right panel.
func (g *gui) openArtifact(id model.ID) {
	g.panelOpen, g.panelTab, g.panelArtifact = true, 0, id
	g.invalidate()
}

func (g *gui) panelView() *mygo.WebView {
	if g.panel == nil {
		v, err := g.win.NewWebView(mygo.WebViewOptions{URL: g.panelURL, BackgroundColor: "#141414"})
		if err != nil {
			log.Printf("cc-engine: panel view: %v", err)
			return nil
		}
		g.panel = v
	}
	return g.panel
}

// ---------------------------------------------------------------- view

type snapshot struct {
	sessions []model.Session
	projects []model.Project
	groups   []tabGroup
	active   *model.Session
	project  model.Project
}

func (g *gui) snapshot() snapshot {
	s := snapshot{sessions: g.svc.Sessions.List(), projects: g.svc.Projects.List()}
	s.groups = groupTabs(s.sessions, s.projects, g.activeProject)
	for i := range s.sessions {
		if s.sessions[i].ID == g.activeSession {
			s.active = &s.sessions[i]
		}
	}
	if s.active == nil {
		if order := flatTabs(s.groups); len(order) > 0 {
			g.activeSession = order[0]
			for i := range s.sessions {
				if s.sessions[i].ID == order[0] {
					s.active = &s.sessions[i]
				}
			}
		}
	}
	if s.active != nil && s.active.Project != "" && g.activeProject == "" {
		g.activeProject = s.active.Project
	}
	s.project, _ = g.svc.Projects.Get(g.activeProject)
	return s
}

func (g *gui) view(c *ui.Context) {
	g.drain()
	if g.win == nil {
		return
	}
	snap := g.snapshot()
	if g.toast != "" {
		c.Toast(g.toast)
		g.toast = ""
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyP) {
		g.pal.Open = true
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyUp) {
		g.toggleMaxTerm()
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyT) {
		g.openNewSession("", "")
	}
	ui.Column(c).Fill().Background(colChrome).Children(func() {
		g.titleBar(c, snap)
		ui.Row(c).Grow(1).MinHeight(0).Children(func() {
			g.body(c, snap)
		})
		g.statusBar(c, snap)
	})
	g.newSessionModal(c)
	if id, ok := command.Palette(c, &g.pal, g.paletteItems()); ok {
		g.runCommand(id)
	}
}

// flat is a small borderless clickable label.
func (g *gui) flat(c *ui.Context, key any, label string, tip string, fg ui.Color) (ui.Element, bool) {
	e := ui.Row(c.Key(key)).Padding(0, 10).Height(28).AlignItems(ui.Center).Radius(4)
	if e.Hovered() {
		e.Background(colFlyout)
	}
	e.Children(func() { ui.Text(c, label).TextColor(fg).FontSize(13) })
	if tip != "" {
		e.Tooltip(tip)
	}
	return e, e.Clicked()
}

func (g *gui) titleBar(c *ui.Context, snap snapshot) {
	bar := c.TitleBar()
	ui.Row(c).Height(max(bar.Height, 38)).Padding(0, bar.Right, 0, bar.Left+8).Gap(2).AlignItems(ui.Center).
		Background(colChrome).Children(func() {
		ui.Text(c, "cc-engine").TextColor(colAccent).Bold().FontSize(13).Margin(0, 8, 0, 0)
		for _, grp := range snap.groups {
			g.projectChip(c, grp.Project, grp.Project.ID == g.activeProject)
			for _, tab := range grp.Tabs {
				g.tab(c, tab, tab.ID == g.activeSession)
			}
		}
		if _, clicked := g.flat(c, "new", "+", "新增工作階段 (Ctrl+Shift+T)", colMuted); clicked {
			g.openNewSession("", "")
		}
		menu := ui.Row(c.Key("menu")).Padding(0, 8).Height(28).AlignItems(ui.Center).Radius(4)
		if menu.Hovered() || g.menuOpen {
			menu.Background(colFlyout)
		}
		menu.Children(func() { ui.Text(c, "▾").TextColor(colMuted) })
		if menu.Clicked() {
			g.menuOpen = !g.menuOpen
		}
		ui.Popover(c, menu, &g.menuOpen, func() { g.dropdown(c, snap) })
		// The free space drags the window.
		ui.Row(c).Grow(1).Height(28).DragWindow()
		if _, clicked := g.flat(c, "pal", "命令 Ctrl+Shift+P", "", colDim); clicked {
			g.pal.Open = true
		}
	})
}

func (g *gui) dropdown(c *ui.Context, snap snapshot) {
	ui.Column(c).Padding(4).Background(colFlyout).Border(1, colLine2).Radius(6).Width(260).Children(func() {
		item := func(key, label string, fn func()) {
			e := ui.Row(c.Key(key)).Padding(6, 10).Radius(4)
			if e.Hovered() {
				e.Background(colLine2)
			}
			e.Children(func() { ui.Text(c, label).TextColor(colText) })
			if e.Clicked() {
				g.menuOpen = false
				fn()
			}
		}
		item("m-new", "新增工作階段…", func() { g.openNewSession("", "") })
		item("m-open", "開啟資料夾…", func() { g.pickFolder("開啟資料夾", g.openFolder) })
		if g.activeProject != "" {
			name := snap.project.Name
			pid := g.activeProject
			item("m-add", "加入資料夾到「"+name+"」…", func() {
				g.pickFolder("加入資料夾", func(p string) { g.addFolder(pid, p) })
			})
		}
		ui.Divider(c)
		for _, p := range snap.projects {
			label := p.Name
			if p.ID == g.activeProject {
				label = "● " + label
			} else {
				label = "   " + label
			}
			pid := p.ID
			item("m-p-"+string(p.ID), label+fmt.Sprintf("  (%d 個資料夾)", len(p.Folders)), func() { g.switchProject(pid) })
		}
		ui.Divider(c)
		item("m-pal", "命令面板", func() { g.pal.Open = true })
	})
}

func (g *gui) projectChip(c *ui.Context, p model.Project, active bool) {
	fg, bg := colMuted, colSurface
	if active {
		fg, bg = colAccent, colSurface
	}
	chip := ui.Row(c.Key("chip-"+string(p.ID))).Padding(2, 8).Height(22).AlignItems(ui.Center).Radius(4).
		Background(bg).Margin(0, 4, 0, 8)
	chip.Children(func() {
		ui.Text(c, p.Name).TextColor(fg).FontSize(12).Bold()
		ui.Text(c, fmt.Sprintf(" %d", len(p.Folders))).TextColor(colDim).FontSize(11)
	})
	chip.Tooltip(chipTooltip(p))
	if chip.Clicked() {
		g.switchProject(p.ID)
	}
}

func chipTooltip(p model.Project) string {
	var parts []string
	for _, f := range p.Folders {
		parts = append(parts, f.Path)
	}
	return p.Name + "\n" + strings.Join(parts, "\n")
}

func (g *gui) tab(c *ui.Context, s model.Session, active bool) {
	bg := colChrome
	if active {
		bg = colPane
	}
	t := ui.Row(c.Key("tab-"+string(s.ID))).Padding(0, 6, 0, 10).Height(32).Gap(6).AlignItems(ui.Center).Background(bg).Radius(6, 6, 0, 0).
		MinWidth(90)
	if !active && t.Hovered() {
		t.Background(colSurface)
	}
	closeHit := false
	t.Children(func() {
		ui.Text(c, "●").TextColor(stateColor(s.State)).FontSize(9)
		title := s.Title
		if s.Worktree != "" {
			title += " ⎇"
		}
		fg := colMuted
		if active {
			fg = colText
		}
		ui.Text(c, title).TextColor(fg).FontSize(13)
		x := ui.Row(c.Key("x-"+string(s.ID))).Padding(0, 5).Height(20).AlignItems(ui.Center).Radius(4)
		if x.Hovered() {
			x.Background(colLine2)
		}
		x.Children(func() { ui.Text(c, "×").TextColor(colDim) })
		closeHit = x.Clicked()
	})
	t.Tooltip(fmt.Sprintf("%s · %s · %s", agentNames[s.Agent], stateLabel(s.State), s.Dir))
	if closeHit {
		g.closeTab(s.ID)
	} else if t.Clicked() {
		g.activate(s.ID)
	}
}

func (g *gui) body(c *ui.Context, snap snapshot) {
	main := func() { g.mainArea(c, snap) }
	if !g.panelOpen {
		ui.Column(c).Fill().Children(main)
		return
	}
	ui.Split(c, &g.panelW, main, func() { g.rightPanel(c, snap) }).SplitSecond().SplitLimits(ui.SplitLimits{}).Fill()
}

func (g *gui) mainArea(c *ui.Context, snap snapshot) {
	s := snap.active
	if s == nil {
		ui.Column(c).Fill().Background(colPane).Justify(ui.Center).AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "尚無工作階段").TextColor(colMuted).FontSize(16)
			if len(snap.projects) == 0 {
				ui.Text(c, "先開啟一個資料夾建立專案").TextColor(colDim)
				if ui.PrimaryButton(c, "開啟資料夾").Clicked() {
					g.pickFolder("開啟資料夾", g.openFolder)
				}
			} else if ui.PrimaryButton(c, "新增工作階段").Clicked() {
				g.openNewSession("", "")
			}
		})
		return
	}
	term, _ := g.svc.Sessions.Terminal(s.ID).(*terminal.Terminal)
	termPane := func() {
		ui.Column(c).Fill().Background(colTerm).Children(func() {
			if term != nil {
				terminal.View(c, term).Fill().AutoFocus()
			}
		})
	}
	if g.maxTerm[s.ID] || term == nil {
		ui.Column(c).Fill().Children(termPane)
		return
	}
	pct := g.splitPct[s.ID]
	if pct == nil {
		v := float32(55)
		pct = &v
		g.splitPct[s.ID] = pct
	}
	view := g.outputView(s.ID)
	ui.SplitVerticalPercent(c, pct, func() {
		ui.Column(c).Fill().Background(colPane).Children(func() {
			if view != nil {
				ui.WebView(c, view).Fill()
			} else {
				ui.Text(c, "輸出面板無法載入").TextColor(colErr)
			}
		})
	}, termPane).Fill()
}

func (g *gui) rightPanel(c *ui.Context, snap snapshot) {
	titles, views := g.panelTitles()
	if g.panelTab >= len(titles) {
		g.panelTab = 0
	}
	g.panelURL = panelURL(views[g.panelTab], g.activeProject)
	switch {
	case g.panelTab == 0 && g.panelArtifact != "":
		g.panelURL += "&artifact=" + string(g.panelArtifact)
	case strings.HasPrefix(views[g.panelTab], "ext:"):
		g.panelURL += "&session=" + string(g.activeSession)
	}
	view := g.panelView()
	if view != nil {
		if cur := view.Page().URL(); cur != "" && !strings.HasSuffix(cur, g.panelURL) {
			view.Page().LoadURL(g.panelURL)
		}
	}
	ui.Column(c).Fill().Background(colPane).Children(func() {
		ui.Row(c).Padding(4, 6).Background(colChrome).Children(func() {
			ui.Tabs(c, &g.panelTab, titles...)
		})
		if view != nil {
			ui.WebView(c, view).Fill()
		}
	})
}

func (g *gui) statusBar(c *ui.Context, snap snapshot) {
	ui.Row(c).Height(24).Padding(0, 10).Gap(14).AlignItems(ui.Center).Background(colChrome).Children(func() {
		item := func(s string, col ui.Color) { ui.Text(c, s).TextColor(col).FontSize(12) }
		if snap.project.Name != "" {
			item("專案 "+snap.project.Name, colMuted)
		}
		if s := snap.active; s != nil {
			item("資料夾 "+filepath.Base(s.Folder), colMuted)
			switch {
			case s.Worktree != "":
				item("⎇ "+s.Branch+" ("+s.Worktree+")", colAccent)
			case s.Branch != "":
				item("⎇ "+s.Branch, colMuted)
			}
			state := agentNames[s.Agent] + " · " + stateLabel(s.State)
			if n := g.svc.Sessions.Queued(s.ID); n > 0 {
				state += fmt.Sprintf(" · 佇列 %d", n)
			}
			item(state, stateColor(s.State))
		}
		if g.fontStatus != "" {
			item(g.fontStatus, colAccent)
		}
		for _, t := range g.svc.UI.statusTexts() {
			item(t, colDim)
		}
		ui.Row(c).Grow(1)
		item("額度 —", colDim)
	})
}

// ---------------------------------------------------------------- new session dialog

func (g *gui) newSessionModal(c *ui.Context) {
	d := &g.dlg
	ui.Modal(c, &d.open, func() {
		plabels, pids := g.projectLabels()
		if len(plabels) == 0 {
			ui.Column(c).Padding(16).Gap(10).Width(420).Children(func() {
				ui.Text(c, "新增工作階段").FontSize(18).Bold()
				ui.Text(c, "還沒有專案。先開啟一個資料夾。").TextColor(colMuted)
				if ui.PrimaryButton(c, "開啟資料夾").Clicked() {
					d.open = false
					g.pickFolder("開啟資料夾", g.openFolder)
				}
			})
			return
		}
		if !contains(plabels, d.project) {
			d.project = plabels[0]
		}
		var proj model.Project
		for i, l := range plabels {
			if l == d.project {
				proj, _ = g.svc.Projects.Get(pids[i])
			}
		}
		flabels := folderLabels(proj)
		if !contains(flabels, d.folder) && len(flabels) > 0 {
			d.folder = flabels[0]
		}
		folderIsGit := false
		for i, l := range flabels {
			if l == d.folder {
				folderIsGit = proj.Folders[i].IsGit
			}
		}
		var alabels []string
		agentID := model.AgentClaude
		for _, a := range model.AllAgents {
			l := agentNames[a]
			for _, info := range g.agents {
				if info.ID == a && !info.Installed {
					l += " (未安裝)"
				}
			}
			if strings.HasPrefix(l, d.agent) {
				d.agent = l
				agentID = a
			}
			alabels = append(alabels, l)
		}
		if !contains(alabels, d.agent) {
			d.agent = alabels[0]
		}
		g.loadModels(agentID)
		mlabels := append([]string{defaultModelLabel}, g.models[agentID]...)
		if !contains(mlabels, d.model) {
			d.model = defaultModelLabel
		}
		ui.Column(c).Padding(16).Gap(10).Width(480).Children(func() {
			ui.Text(c, "新增工作階段").FontSize(18).Bold()
			field := func(label string, body func()) {
				ui.Row(c.Key(label)).Gap(10).AlignItems(ui.Center).Children(func() {
					ui.Text(c, label).Width(80).TextColor(colMuted)
					body()
				})
			}
			field("專案", func() { ui.Select(c, &d.project, plabels).Grow(1) })
			field("資料夾", func() { ui.Select(c, &d.folder, flabels).Grow(1) })
			field("Agent", func() { ui.Select(c, &d.agent, alabels).Grow(1) })
			field("模型", func() { ui.Select(c, &d.model, mlabels).Grow(1) })
			field("任務名稱", func() { ui.TextInput(c, &d.title).Grow(1).Placeholder("例如: 併發登出") })
			field("初始提示", func() { ui.TextArea(c, &d.prompt).Grow(1).Height(70) })
			field("隔離", func() {
				ui.Switch(c, &d.isolate).Disabled(!folderIsGit)
				txt := "在新的 git worktree 工作 (以任務命名)"
				if !folderIsGit {
					txt = "此資料夾不是 git 儲存庫"
				}
				ui.Text(c, txt).TextColor(colMuted)
			})
			if d.err != "" {
				ui.Text(c, d.err).TextColor(colErr)
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					d.open = false
				}
				create := ui.PrimaryButton(c, "建立").Disabled(d.busy)
				if create.Clicked() {
					g.createSession()
				}
			})
		})
	})
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
