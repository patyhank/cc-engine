package app

import (
	"context"
	"encoding/json"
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
	"github.com/patyhank/cc-engine/internal/agents"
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
	cardViews     map[model.ID]*mygo.WebView // floating cards over native terminals
	cardSize      map[model.ID][2]int        // their content size in CSS px (w, h); h 0 = empty
	splitPct      map[model.ID]*float32
	maxTerm       map[model.ID]bool
	panel         *mygo.WebView
	panelURL      string
	panelTab      int
	panelArtifact model.ID // artifact to preselect in the 成品 tab (ui.openArtifact)
	panelW        float32
	panelOpen     bool

	dlg       newSessionDialog
	pdlg      projectSettings
	st        uiState
	typed     map[model.ID]bool // sessions that got keyboard input (guarded by mu)
	bar       ctxBar
	splitOpen bool
	logoOpen  bool
	scaled    bool
	baseTheme *ui.Theme
	models    map[string][]agents.ModelInfo
	agents    []extapi.AgentInfo
	pal       command.State
	menuOpen  bool
	extKeys   []extKey // extension command keybindings (guarded by mu)
	toast     string
	usageTxt  string    // UsageStatusText of the latest snapshot (guarded by mu)
	usageSev  string    // its severity: ok, warn, err or ""
	bind      *Bindings // bridge dispatcher (set by Run); used by the MCP indicator

	fontBusy   bool   // the Chinese font is downloading
	fontStatus string // its progress, shown in the status bar
}

func newGUI(svc *Services) *gui {
	g := &gui{
		svc: svc, outViews: map[model.ID]*mygo.WebView{}, cardViews: map[model.ID]*mygo.WebView{}, cardSize: map[model.ID][2]int{}, splitPct: map[model.ID]*float32{},
		maxTerm: map[model.ID]bool{}, panelW: 380, panelOpen: true, models: map[string][]agents.ModelInfo{},
		st: loadUIState(), typed: map[model.ID]bool{},
	}
	g.pal.Label = "命令面板"
	g.pal.Placeholder = "輸入命令…"
	g.pal.EmptyText = "沒有符合的命令"
	if p, ok := startupProject(svc.Projects.List(), g.st.LastProject); ok {
		g.activeProject = p.ID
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
		Title:           "CC Engine",
		Width:           1360,
		Height:          860,
		MinWidth:        760,
		MinHeight:       480,
		BackgroundColor: "#1C1C1C",
		TitleBarStyle:   mygo.TitleBarHidden,
		Content:         ui.View(g.view),
	})
	g.win.OnClosed(func() { g.svc.Sessions.CloseAll() })
	go g.startup()
	go g.watchUsage()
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
			for id, v := range g.cardViews {
				if v != nil {
					m["cards:"+string(id)] = v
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

// startup detects the installed agents, then opens the window straight into a
// running default-agent terminal: the last project (or the scratch project on
// a first launch with nothing configured).
func (g *gui) startup() {
	l, _ := g.svc.Agents.List(context.Background())
	g.post(func() {
		if l != nil {
			g.agents = l
		}
		g.loadExtKeys()
		g.startupOpen()
	})
}

func (g *gui) startupOpen() {
	p, ok := startupProject(g.svc.Projects.List(), g.st.LastProject)
	if !ok {
		var err error
		if p, err = ensureScratch(g.svc.Projects, scratchDir()); err != nil {
			g.toast = "無法建立 Scratch 專案: " + err.Error()
			return
		}
	}
	g.switchProject(p.ID)
	if g.projectHasTab(p.ID) {
		return
	}
	g.launch(tabSpec{project: p.ID})
}

func (g *gui) projectHasTab(id model.ID) bool {
	for _, s := range g.svc.Sessions.List() {
		if s.Project == id {
			return true
		}
	}
	return false
}

// tabSpec describes a tab to open. Empty agent means the project's default
// agent (and default model); replace is a fresh tab that this one supersedes.
type tabSpec struct {
	project model.ID
	folder  string
	agent   model.AgentID
	model   string
	replace model.ID
	resume  string // the agent's own session id to continue (crash restart)
}

// launch opens a tab with the agent's own TUI in the project's folder.
func (g *gui) launch(sp tabSpec) {
	if sp.project == "" {
		sp.project = g.activeProject
	}
	p, ok := g.svc.Projects.Get(sp.project)
	if !ok || len(p.Folders) == 0 {
		g.toast = "請先開啟一個資料夾"
		return
	}
	folder := p.Folders[0]
	for _, f := range p.Folders {
		if sp.folder != "" && sameDir(f.Path, sp.folder) {
			folder = f
		}
	}
	if sp.agent == "" {
		sp.agent = resolveAgent(p, g.st.DefaultAgent, g.agents)
		if sp.model == "" {
			sp.model = resolveModel(p, sp.agent)
		}
	}
	req := core.OpenRequest{Project: p.ID, Folder: folder.Path, Dir: folder.Path, Agent: sp.agent, Model: sp.model, Resume: sp.resume}
	go func() {
		s, err := g.svc.Sessions.Open(context.Background(), req)
		g.post(func() {
			if err != nil {
				g.toast = "無法開啟 " + agentNames[req.Agent] + ": " + err.Error()
				return
			}
			g.activate(s.ID)
			if sp.replace != "" && sp.replace != s.ID {
				g.closeTab(sp.replace)
				g.activate(s.ID)
			}
		})
	}()
}

// isFresh reports whether the tab can still be swapped for another agent or
// folder: nothing was typed or sent to it yet.
func (g *gui) isFresh(id model.ID) bool {
	s, ok := g.svc.Sessions.Get(id)
	if !ok || s.State != model.StateIdle || s.Task != "" {
		return false
	}
	if s.Agent.UsesACP() { // typing happens in the page: fresh until the conversation has output
		return len(g.svc.Sessions.Output(id, 1)) == 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.typed[id]
}

// respawn applies a context-bar change: a fresh tab is replaced, a used one
// stays and a new tab opens next to it.
func (g *gui) respawn(old model.ID, sp tabSpec) {
	if g.isFresh(old) {
		sp.replace = old
	}
	g.launch(sp)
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
	g.focusACP(id)
	if s, ok := g.svc.Sessions.Get(id); ok && s.Project != "" {
		g.activeProject = s.Project
		g.rememberProject()
	}
	g.invalidate()
}

func (g *gui) rememberProject() {
	if g.activeProject != "" && g.st.LastProject != g.activeProject {
		g.st.LastProject = g.activeProject
		g.st.save()
	}
}

func (g *gui) switchProject(id model.ID) {
	g.activeProject = id
	g.rememberProject()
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
	if v := g.cardViews[id]; v != nil {
		v.Destroy()
	}
	delete(g.cardViews, id)
	delete(g.cardSize, id)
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

// toggleTranscript shows or hides the structured transcript pane above native terminals.
func (g *gui) toggleTranscript() {
	g.st.ShowTranscript = !g.st.ShowTranscript
	g.st.save()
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
	if dir, ok := zoomChord(mods, key); ok {
		g.adjustScale(scaleUI, dir)
		return true
	}
	if cmd, ok := g.extKeyFor(mods, key); ok {
		g.runExt(cmd)
		g.invalidate()
		return true
	}
	switch {
	case mods == ui.Ctrl|ui.Shift && key == ui.KeyP:
		g.pal.Open = true
	case mods == ui.Ctrl|ui.Shift && key == ui.KeyUp:
		g.toggleMaxTerm()
	case mods == ui.Ctrl|ui.Shift && key == ui.KeyO:
		g.toggleTranscript()
	case mods == ui.Ctrl|ui.Shift && key == ui.KeyT:
		g.launch(tabSpec{})
	case mods == ui.Ctrl && key == ui.KeyTab:
		g.cycle(1)
	case mods == ui.Ctrl|ui.Shift && key == ui.KeyTab:
		g.cycle(-1)
	default:
		g.mu.Lock()
		g.typed[g.activeSession] = true
		g.mu.Unlock()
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
	g.dlg = newSessionDialog{open: true, model: defaultModelLabel}
	for i, id := range ids {
		if id == project {
			g.dlg.project = labels[i]
		}
	}
	if p, ok := g.svc.Projects.Get(project); ok {
		a := resolveAgent(p, g.st.DefaultAgent, g.agents)
		g.dlg.agent = agentNames[a]
		if m := resolveModel(p, a); m != "" {
			g.dlg.model = m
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
	cur := g.activeSession
	if p, ok := g.svc.Projects.ForPath(path); ok {
		g.switchProject(p.ID)
		if !g.projectHasTab(p.ID) || cur != "" {
			g.respawnIn(cur, tabSpec{project: p.ID, folder: path})
		}
		return
	}
	p, err := g.svc.Projects.Create(filepath.Base(path), path)
	if err != nil {
		g.toast = "無法建立專案: " + err.Error()
		return
	}
	g.switchProject(p.ID)
	g.respawnIn(cur, tabSpec{project: p.ID})
}

// respawnIn opens the default agent in a project, replacing the given tab
// when it is still fresh.
func (g *gui) respawnIn(old model.ID, sp tabSpec) {
	if old != "" {
		g.respawn(old, sp)
		return
	}
	g.launch(sp)
}

func (g *gui) addFolder(project model.ID, path string) {
	if _, err := g.svc.Projects.AddFolder(project, path); err != nil {
		g.toast = "無法加入資料夾: " + err.Error()
		return
	}
	g.toast = "已加入資料夾 " + filepath.Base(path)
	g.invalidate()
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
	agent := resolveAgent(proj, g.st.DefaultAgent, g.agents)
	for _, a := range model.AllAgents {
		if agentNames[a] == d.agent {
			agent = a
		}
	}
	mdl := choiceID(g.modelChoices(agent, folder.Path, "", ""), d.model)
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
		{ID: "session.new", Title: "新增分頁 (預設 Agent)", Detail: "在目前專案的第一個資料夾", Shortcut: command.Shortcut{Mods: ui.Ctrl | ui.Shift, Key: ui.KeyT}},
		{ID: "session.advanced", Title: "進階新增分頁…", Detail: "資料夾、模型、任務名稱、初始提示、隔離 worktree"},
		{ID: "folder.open", Title: "開啟資料夾…", Detail: "加入既有專案或建立新專案"},
		{ID: "project.settings", Title: "專案設定…", Detail: "預設 Agent 與模型"},
		{ID: "terminal.max", Title: "最大化 / 還原終端機", Shortcut: command.Shortcut{Mods: ui.Ctrl | ui.Shift, Key: ui.KeyUp}},
		{ID: "view.transcript", Title: "結構化檢視 (逐字稿)", Detail: "在終端機上方顯示 / 隱藏整理過的對話", Shortcut: command.Shortcut{Mods: ui.Ctrl | ui.Shift, Key: ui.KeyO}},
		{ID: "panel.toggle", Title: "顯示 / 隱藏右側面板"},
		{ID: "panel.artifacts", Title: "右側面板: 成品"},
		{ID: "panel.tasks", Title: "右側面板: 任務"},
		{ID: "mcp.open", Title: "MCP 伺服器", Detail: "管理所有 agent 共用的 MCP 設定", Keywords: "mcp plug server"},
		{ID: "tab.close", Title: "關閉目前分頁", Disabled: g.activeSession == ""},
		{ID: "tab.next", Title: "下一個分頁", Shortcut: command.Shortcut{Mods: ui.Ctrl, Key: ui.KeyTab}},
		{ID: "tab.prev", Title: "上一個分頁", Shortcut: command.Shortcut{Mods: ui.Ctrl | ui.Shift, Key: ui.KeyTab}},
	}
	items = append(items, g.fontItems()...)
	items = append(items, scaleItems()...)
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
	case id == "mcp.open":
		g.showMCP()
	case id == "session.new":
		g.launch(tabSpec{})
	case id == "session.advanced":
		g.openNewSession("", "")
	case id == "project.settings":
		g.openProjectSettings()
	case id == "folder.open":
		g.pickFolder("開啟資料夾", g.openFolder)
	case id == "terminal.max":
		g.toggleMaxTerm()
	case id == "view.transcript":
		g.toggleTranscript()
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
	case g.runScaleCommand(id):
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
		g.runExt(strings.TrimPrefix(id, "ext:"))
	}
	g.invalidate()
}

// runExt runs an extension command with the user's current focus.
func (g *gui) runExt(cmd string) {
	ex := g.svc.Extensions
	if ex == nil {
		return
	}
	cc := extapi.CommandContext{Project: g.activeProject, Session: g.activeSession}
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
	g.zoomView(v, id)
	return v
}

// cardsView is the small page of floating cards (handoff proposals, notices,
// "waiting for you") docked over a native terminal.
func (g *gui) cardsView(id model.ID) *mygo.WebView {
	if v, ok := g.cardViews[id]; ok {
		return v
	}
	v, err := g.win.NewWebView(mygo.WebViewOptions{URL: "/cards.html?session=" + string(id), BackgroundColor: "#1C1C1C"})
	if err != nil {
		log.Printf("cc-engine: cards view: %v", err)
		g.cardViews[id] = nil
		return nil
	}
	g.cardViews[id] = v
	g.zoomView(v, id)
	return v
}

// setCardsSize records the cards page's content size (CSS px) and redraws.
func (g *gui) setCardsSize(id model.ID, w, h int) {
	if g.cardSize[id] != [2]int{w, h} {
		g.cardSize[id] = [2]int{w, h}
		g.invalidate()
	}
}

// acpView is the full-tab conversation + composer page of an ACP session.
func (g *gui) acpView(id model.ID) *mygo.WebView {
	if v, ok := g.outViews[id]; ok {
		return v
	}
	v, err := g.win.NewWebView(mygo.WebViewOptions{URL: "/acp.html?session=" + string(id), BackgroundColor: "#141414"})
	if err != nil {
		log.Printf("cc-engine: acp view: %v", err)
		g.outViews[id] = nil
		return nil
	}
	g.outViews[id] = v
	g.zoomView(v, id)
	v.Page().OnDOMReady(func() { g.focusComposer(v) })
	return v
}

// focusComposer gives the page's keyboard focus to the composer textarea.
func (g *gui) focusComposer(v *mygo.WebView) {
	v.Focus()
	go func() {
		_, _ = v.Page().Eval("var t = document.getElementById('input'); if (t) t.focus();")
	}()
}

// focusACP focuses the composer of an ACP session's tab once it shows.
func (g *gui) focusACP(id model.ID) {
	s, ok := g.svc.Sessions.Get(id)
	if !ok || !s.Agent.UsesACP() {
		return
	}
	g.post(func() {
		if v := g.outViews[id]; v != nil {
			g.focusComposer(v)
		}
	})
}

func (g *gui) panelTitles() ([]string, []string) {
	titles := []string{"成品", "任務", "用量", "MCP"}
	views := []string{"artifacts", "tasks", "usage", "mcp"}
	if ex := g.svc.Extensions; ex != nil {
		for _, v := range ex.Views() { // panels first, then tabs
			titles = append(titles, v.Panel.Title)
			views = append(views, "ext:"+v.Panel.ID)
		}
	}
	return titles, views
}

func panelURL(view string, project model.ID) string {
	if view == "usage" {
		return "/usage.html"
	}
	if view == "mcp" {
		return "/mcp.html"
	}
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
		v.Page().SetZoomFactor(float64(uiZoom))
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
	if !g.scaled {
		g.scaled = true
		g.applyScale()
	}
	if g.baseTheme == nil {
		t := *c.Theme()
		g.baseTheme = &t
	}
	th := themeScaled(*g.baseTheme)
	c.SetTheme(&th)
	snap := g.snapshot()
	if g.toast != "" {
		c.Toast(g.toast)
		g.toast = ""
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyP) {
		g.pal.Open = true
	}
	if c.Shortcut(ui.Ctrl, ui.KeyEqual) || c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyEqual) {
		g.adjustScale(scaleUI, 1)
	}
	if c.Shortcut(ui.Ctrl, ui.KeyMinus) {
		g.adjustScale(scaleUI, -1)
	}
	if c.Shortcut(ui.Ctrl, ui.Key0) {
		g.adjustScale(scaleUI, 0)
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyUp) {
		g.toggleMaxTerm()
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyO) {
		g.toggleTranscript()
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyT) {
		g.launch(tabSpec{})
	}
	ui.Column(c).Fill().Background(colChrome).Children(func() {
		g.titleBar(c, snap)
		ui.Row(c).Grow(1).MinHeight(0).Children(func() {
			g.body(c, snap)
		})
		g.statusBar(c, snap)
	})
	g.newSessionModal(c)
	g.projectSettingsModal(c)
	if id, ok := command.Palette(c, &g.pal, g.paletteItems()); ok {
		g.runCommand(id)
	}
}

// flat is a small borderless clickable label.
func (g *gui) flat(c *ui.Context, key any, label string, tip string, fg ui.Color) (ui.Element, bool) {
	e := ui.Row(c.Key(key)).Padding(0, 10).Height(z(28)).AlignItems(ui.Center).Radius(4)
	if e.Hovered() {
		e.Background(colFlyout)
	}
	e.Children(func() { ui.Text(c, label).TextColor(fg).FontSize(z(13)) })
	if tip != "" {
		e.Tooltip(tip)
	}
	return e, e.Clicked()
}

func (g *gui) titleBar(c *ui.Context, snap snapshot) {
	bar := c.TitleBar()
	ui.Row(c).Height(max(bar.Height, z(38))).Padding(0, bar.Right, 0, bar.Left+8).Gap(2).AlignItems(ui.Center).
		Background(colChrome).Children(func() {
		g.logo(c, snap)
		for _, grp := range snap.groups {
			g.projectChip(c, grp.Project, grp.Project.ID == g.activeProject)
			for _, tab := range grp.Tabs {
				g.tab(c, tab, tab.ID == g.activeSession)
			}
		}
		// Split "+": the project's default agent now, the arrow lists the agents.
		if g.iconBtn(c, "new", "plus", "新分頁: 預設 Agent (Ctrl+Shift+T)", colMuted).Clicked() {
			g.launch(tabSpec{})
		}
		arrow := g.iconBtn(c, "new-menu", "chevron-down", "選擇 Agent", colMuted)
		if arrow.Clicked() {
			g.toggleMenu(&g.splitOpen)
		}
		ui.Popover(c, arrow, &g.splitOpen, func() { g.agentMenu(c, snap) })
		// The free space drags the window.
		ui.Row(c).Grow(1).Height(z(28)).DragWindow()
		if g.iconBtn(c, "pal", "search", "命令面板 (Ctrl+Shift+P)", colMuted).Clicked() {
			g.pal.Open = true
		}
		menu := g.iconBtn(c, "menu", "ellipsis", "選單", colMuted)
		if menu.Clicked() {
			g.toggleMenu(&g.menuOpen)
		}
		ui.Popover(c, menu, &g.menuOpen, func() { g.dropdown(c, snap, &g.menuOpen) })
	})
}

// iconBtn is a small borderless icon button with a tooltip.
// logo is the app icon at the left of the title bar; it opens the app menu.
func (g *gui) logo(c *ui.Context, snap snapshot) {
	e := ui.Row(c.Key("logo")).Width(z(30)).Height(z(28)).Justify(ui.Center).AlignItems(ui.Center).Radius(4).Margin(0, 6, 0, 0).Label("CC Engine")
	if e.Hovered() || g.logoOpen {
		e.Background(colFlyout)
	}
	e.Children(func() {
		if l := logoSVG(); l != nil {
			ui.Image(c, l).Width(z(16)).Height(z(16))
		}
	})
	e.Tooltip("CC Engine " + Version)
	if e.Clicked() {
		g.toggleMenu(&g.logoOpen)
	}
	ui.Popover(c, e, &g.logoOpen, func() { g.dropdown(c, snap, &g.logoOpen) })
}

func (g *gui) iconBtn(c *ui.Context, key any, name, tip string, fg ui.Color) ui.Element {
	e := ui.Row(c.Key(key)).Width(z(28)).Height(z(28)).Justify(ui.Center).AlignItems(ui.Center).Radius(4).Label(tip)
	if e.Hovered() {
		e.Background(colFlyout)
	}
	e.Children(func() { icon(c, name, 16, fg) })
	e.Tooltip(tip)
	return e
}

// menuItem is one row of a flyout: icon, label, optional hint.
func (g *gui) menuItem(c *ui.Context, key, ico, label, hint string, fn func(), closeFlag *bool) {
	e := ui.Row(c.Key(key)).Padding(6, 10).Gap(8).Radius(4).AlignItems(ui.Center)
	if e.Hovered() {
		e.Background(colLine2)
	}
	e.Children(func() {
		if ico != "" {
			icon(c, ico, 16, colMuted)
		} else {
			ui.Row(c).Width(z(16))
		}
		ui.Text(c, label).TextColor(colText)
		ui.Row(c).Grow(1)
		if hint != "" {
			ui.Text(c, hint).TextColor(colDim).FontSize(z(12))
		}
	})
	if e.Clicked() {
		*closeFlag = false
		fn()
	}
}

// agentMenu is the arrow beside "+": installed agents to open directly, and
// the advanced dialog.
func (g *gui) agentMenu(c *ui.Context, snap snapshot) {
	ui.Column(c).Padding(4).Background(colFlyout).Border(1, colLine2).Radius(6).Width(z(250)).Children(func() {
		def := resolveAgent(snap.project, g.st.DefaultAgent, g.agents)
		folder := ""
		if s := snap.active; s != nil && s.Project == g.activeProject {
			folder = s.Folder
		}
		for _, a := range installedAgents(g.agents) {
			a := a
			hint := ""
			if a == def {
				hint = "預設"
			}
			g.menuItem(c, "ag-"+string(a), agentIcon(a), agentNames[a], hint, func() {
				g.launch(tabSpec{project: g.activeProject, folder: folder, agent: a})
			}, &g.splitOpen)
		}
		ui.Divider(c)
		g.menuItem(c, "ag-more", "ellipsis", "更多選項…", "", func() { g.openNewSession("", "") }, &g.splitOpen)
	})
}

// toggleMenu flips one title-bar menu and closes the others.
func (g *gui) toggleMenu(target *bool) {
	toggleExclusive(target, &g.splitOpen, &g.logoOpen, &g.menuOpen)
}

// toggleExclusive flips *target and forces every other flag in all closed, so
// at most one popover is open at a time.
func toggleExclusive(target *bool, all ...*bool) {
	open := !*target
	for _, f := range all {
		*f = false
	}
	*target = open
}

// dropdown is the app menu; closeFlag is the open flag of the popover that
// hosts it (the logo's or the "..." button's), so each anchor owns its state.
func (g *gui) dropdown(c *ui.Context, snap snapshot, closeFlag *bool) {
	ui.Column(c).Padding(4).Background(colFlyout).Border(1, colLine2).Radius(6).Width(z(280)).Children(func() {
		g.menuItem(c, "m-new", "plus", "新增分頁 (預設 Agent)", "Ctrl+Shift+T", func() { g.launch(tabSpec{}) }, closeFlag)
		g.menuItem(c, "m-adv", "ellipsis", "進階新增分頁…", "", func() { g.openNewSession("", "") }, closeFlag)
		g.menuItem(c, "m-open", "folder-open", "開啟資料夾…", "", func() { g.pickFolder("開啟資料夾", g.openFolder) }, closeFlag)
		if g.activeProject != "" {
			pid := g.activeProject
			g.menuItem(c, "m-add", "folder", "加入資料夾到「"+snap.project.Name+"」…", "", func() {
				g.pickFolder("加入資料夾", func(p string) { g.addFolder(pid, p) })
			}, closeFlag)
			g.menuItem(c, "m-set", "settings", "專案設定…", "", g.openProjectSettings, closeFlag)
		}
		ui.Divider(c)
		for _, p := range snap.projects {
			ico := ""
			if p.ID == g.activeProject {
				ico = "check"
			}
			pid := p.ID
			g.menuItem(c, "m-p-"+string(p.ID), ico, p.Name, fmt.Sprintf("%d 個資料夾", len(p.Folders)), func() { g.switchProject(pid) }, closeFlag)
		}
		ui.Divider(c)
		g.menuItem(c, "m-mcp", "plug", "MCP 伺服器…", "", g.showMCP, closeFlag)
		g.menuItem(c, "m-pal", "search", "命令面板", "Ctrl+Shift+P", func() { g.pal.Open = true }, closeFlag)
		g.menuItem(c, "m-about", "", "關於 CC Engine "+Version, "", func() { g.toast = "CC Engine " + Version }, closeFlag)
	})
}

func (g *gui) projectChip(c *ui.Context, p model.Project, active bool) {
	fg, bg := colMuted, colSurface
	if active {
		fg, bg = colAccent, colSurface
	}
	chip := ui.Row(c.Key("chip-"+string(p.ID))).Padding(2, 8).Height(z(22)).AlignItems(ui.Center).Radius(4).
		Background(bg).Margin(0, 4, 0, 8)
	chip.Children(func() {
		ui.Text(c, p.Name).TextColor(fg).FontSize(z(12)).Bold()
		ui.Text(c, fmt.Sprintf(" %d", len(p.Folders))).TextColor(colDim).FontSize(z(11))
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
	t := ui.Row(c.Key("tab-"+string(s.ID))).Padding(0, 6, 0, 10).Height(z(32)).Gap(6).AlignItems(ui.Center).Background(bg).Radius(6, 6, 0, 0).
		MinWidth(90)
	if !active && t.Hovered() {
		t.Background(colSurface)
	}
	closeHit := false
	t.Children(func() {
		icon(c, agentIcon(s.Agent), 14, stateColor(s.State))
		title := s.Title
		if s.Worktree != "" {
			title += " ⎇"
		}
		fg := colMuted
		if active {
			fg = colText
		}
		ui.Text(c, ellipsize(title, 24)).TextColor(fg).FontSize(z(13))
		x := ui.Row(c.Key("x-"+string(s.ID))).Padding(0, 5).Height(z(20)).AlignItems(ui.Center).Radius(4)
		if x.Hovered() {
			x.Background(colLine2)
		}
		x.Children(func() { ui.Text(c, "×").TextColor(colDim) })
		closeHit = x.Clicked()
	})
	t.Tooltip(g.tabTooltip(s))
	if closeHit {
		g.closeTab(s.ID)
	} else if t.Clicked() {
		g.activate(s.ID)
	}
}

// tabTooltip: full title, then project / folder, then agent · model · state.
func (g *gui) tabTooltip(s model.Session) string {
	proj := string(s.Project)
	for _, p := range g.svc.Projects.List() {
		if p.ID == s.Project {
			proj = p.Name
		}
	}
	mdl := s.Model
	if mdl == "" {
		mdl = defaultModelLabel
		if l := g.svc.Sessions.LiveModel(s.ID); l != "" {
			mdl += "（" + l + "）"
		}
	}
	return fmt.Sprintf("%s\n%s · %s\n%s · %s · %s", s.Title, proj, s.Dir, agentNames[s.Agent], mdl, stateLabel(s.State))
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
			icon(c, "terminal", 28, colDim)
			ui.Text(c, "沒有開啟的分頁").TextColor(colMuted).FontSize(z(15))
			if p := snap.project; p.ID != "" {
				a := resolveAgent(p, g.st.DefaultAgent, g.agents)
				if ui.PrimaryButton(c, "開啟 "+agentNames[a]).Clicked() {
					g.launch(tabSpec{})
				}
			}
			if ui.Button(c, "開啟資料夾…").Clicked() {
				g.pickFolder("開啟資料夾", g.openFolder)
			}
		})
		return
	}
	ui.Column(c).Fill().Children(func() {
		g.contextBar(c, snap, s)
		g.crashBar(c, s)
		ui.Column(c).Grow(1).MinHeight(0).Children(func() { g.mainBody(c, snap, s) })
	})
}

// ctxBar holds the bound values of the context bar's dropdowns.
type ctxBar struct {
	sess                        model.ID
	project, folder, agent, mdl string
}

const openFolderLabel = "＋ 開啟資料夾…"

// contextBar is the slim line above the terminal: project, folder, agent and
// model of the active tab. Changing one swaps a fresh tab (nothing typed yet)
// for a new one, or opens a new tab next to a used one.
func (g *gui) contextBar(c *ui.Context, snap snapshot, s *model.Session) {
	plabels, pids := g.projectLabels()
	b := &g.bar
	var proj model.Project
	for i, id := range pids {
		if id == s.Project {
			b.project, proj = plabels[i], snap.projects[i]
		}
	}
	flabels := folderLabels(proj)
	b.folder = ""
	for i, f := range proj.Folders {
		if sameDir(f.Path, s.Folder) && i < len(flabels) {
			b.folder = flabels[i]
		}
	}
	var alabels []string
	for _, a := range installedAgents(g.agents) {
		alabels = append(alabels, agentNames[a])
	}
	if !contains(alabels, agentNames[s.Agent]) {
		alabels = append(alabels, agentNames[s.Agent])
	}
	b.agent = agentNames[s.Agent]
	mcur := s.Model
	if mcur == "" && s.Agent.UsesACP() {
		if as := g.svc.Sessions.ACPSession(s.ID); as != nil {
			mcur = as.State().Model
		}
	}
	mchoices := g.modelChoices(s.Agent, s.Folder, s.ID, mcur)
	mlabels := choiceLabels(mchoices)
	b.mdl = choiceLabel(mchoices, mcur)
	before := *b
	popts := append(append([]string(nil), plabels...), openFolderLabel)
	ui.Row(c).Height(z(38)).Padding(0, 12).Gap(8).AlignItems(ui.Center).Background(colChrome).Children(func() {
		sel := func(key, ico string, v *string, opts []string, lo, hi float32) {
			icon(c, ico, 15, colDim)
			ui.Select(c.Key(key), v, opts).Width(z(selectWidth(opts, *v, lo, hi)))
		}
		sel("cb-p", "box", &b.project, popts, 110, 220)
		sel("cb-f", "folder", &b.folder, flabels, 100, 220)
		ui.Row(c).Width(z(8))
		icon(c, agentIcon(s.Agent), 15, colAccent)
		ui.Select(c.Key("cb-a"), &b.agent, alabels).Width(z(selectWidth(alabels, b.agent, 110, 180)))
		ui.Select(c.Key("cb-m"), &b.mdl, mlabels).Width(z(selectWidth(mlabels, b.mdl, 140, 320)))
		ui.Row(c).Grow(1)
		g.mcpIndicator(c, s)
		if !s.Agent.UsesACP() {
			col := colDim
			tip := "結構化檢視 (Ctrl+Shift+O)"
			if g.st.ShowTranscript {
				col, tip = colAccent, "關閉結構化檢視 (Ctrl+Shift+O)"
			}
			if g.iconBtn(c, "cb-tx", "list-tree", tip, col).Clicked() {
				g.toggleTranscript()
			}
		}
	})
	switch {
	case b.project != before.project:
		if b.project == openFolderLabel {
			*b = before
			g.pickFolder("開啟資料夾", g.openFolder)
			return
		}
		for i, l := range plabels {
			if l == b.project {
				g.activeProject = pids[i]
				g.rememberProject()
				g.respawn(s.ID, tabSpec{project: pids[i]})
			}
		}
	case b.folder != before.folder:
		for i, l := range flabels {
			if l == b.folder {
				g.respawn(s.ID, tabSpec{project: s.Project, folder: proj.Folders[i].Path, agent: s.Agent, model: s.Model})
			}
		}
	case b.agent != before.agent:
		for _, a := range model.AllAgents {
			if agentNames[a] == b.agent {
				g.respawn(s.ID, tabSpec{project: s.Project, folder: s.Folder, agent: a})
			}
		}
	case b.mdl != before.mdl:
		m := choiceID(mchoices, b.mdl)
		g.respawn(s.ID, tabSpec{project: s.Project, folder: s.Folder, agent: s.Agent, model: m})
	}
}

// crashBar is the inline notice under the context bar of a tab whose agent
// exited with a non-zero code.
func (g *gui) crashBar(c *ui.Context, s *model.Session) {
	ci, ok := g.svc.Sessions.Crash(s.ID)
	if !ok {
		return
	}
	link := func(key, label string, fn func()) {
		b := ui.Row(c.Key(key)).Padding(2, 6).Radius(4).AlignItems(ui.Center)
		if b.Hovered() {
			b.Background(colLine2)
		}
		b.Children(func() { ui.Text(c, label).TextColor(colAccent).FontSize(z(13)) })
		b.Tooltip(label)
		if b.Clicked() {
			fn()
		}
	}
	ui.Row(c.Key("crash-"+string(s.ID))).Height(z(32)).Padding(0, 10).Gap(4).AlignItems(ui.Center).Background(colSurface).Children(func() {
		icon(c, "circle-alert", 15, colErr)
		ui.Text(c, crashNotice(s.Agent, ci.Code)).TextColor(colErr).FontSize(z(13))
		ui.Text(c, "·").TextColor(colDim)
		if ci.Log != "" {
			link("crash-log", "開啟記錄", func() {
				if err := openPath(ci.Log); err != nil {
					g.toast = "無法開啟記錄: " + err.Error()
				}
			})
			ui.Text(c, "·").TextColor(colDim)
		}
		link("crash-restart", "重新啟動", func() { g.restart(*s) })
		ui.Row(c).Grow(1)
		link("crash-dismiss", "×", func() { g.svc.Sessions.DismissCrash(s.ID) })
	})
}

// restart relaunches a crashed tab's agent in the same folder, continuing the
// agent's own session when a hook told us its id (claude -r, codex resume).
func (g *gui) restart(s model.Session) {
	g.launch(tabSpec{project: s.Project, folder: s.Folder, agent: s.Agent, model: s.Model, replace: s.ID, resume: s.AgentRef})
}

func (g *gui) mainBody(c *ui.Context, snap snapshot, s *model.Session) {
	if s.Agent.UsesACP() {
		view := g.acpView(s.ID)
		ui.Column(c).Fill().Background(colPane).Children(func() {
			if view != nil {
				ui.WebView(c, view).Fill()
			} else {
				ui.Text(c, "對話面板無法載入").TextColor(colErr)
			}
		})
		return
	}
	term, _ := g.svc.Sessions.Terminal(s.ID).(*terminal.Terminal)
	termPane := func() {
		// Inner padding like Windows Terminal, so the first column is not flush with the pane edge.
		ui.Column(c).Fill().Background(colTerm).Padding(z(4), z(8), 0, z(8)).Children(func() {
			if term != nil {
				terminal.View(c, term).Fill().AutoFocus()
				g.cardsOverlay(c, s.ID)
			}
		})
	}
	if !g.st.ShowTranscript || g.maxTerm[s.ID] || term == nil {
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

// cardsOverlay docks the floating cards page at the top-right of the terminal,
// sized to its content (a 1px sliver while empty so the page keeps running).
func (g *gui) cardsOverlay(c *ui.Context, id model.ID) {
	v := g.cardsView(id)
	if v == nil {
		return
	}
	sz := g.cardSize[id]
	zf := uiZoom * float32(pctOrDefault(g.st.OutScale)) / 100
	w, h := float32(1), float32(1)
	if sz[1] > 0 && sz[0] > 0 {
		w, h = float32(sz[0])*zf, float32(sz[1])*zf
	}
	ui.WebView(c.Key("cards-"+string(id)), v).Absolute().Top(z(8)).Right(z(18)).Width(w).Height(h)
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
		ui.Row(c).Padding(4, 6).Gap(2).Height(z(34)).AlignItems(ui.Center).Background(colChrome).Children(func() {
			for i, t := range titles {
				i, t := i, t
				on := i == g.panelTab
				fg := colMuted
				if on {
					fg = colText
				}
				e := ui.Row(c.Key("pt-"+views[i])).Padding(0, 8).Gap(6).Height(z(26)).AlignItems(ui.Center).Radius(4).Label(t)
				if on {
					e.Background(colSurface)
				} else if e.Hovered() {
					e.Background(colFlyout)
				}
				e.Children(func() {
					ico := panelIcon(views[i])
					icon(c, ico, 16, map[bool]ui.Color{true: colAccent, false: fg}[on])
					if on {
						ui.Text(c, t).TextColor(fg).FontSize(z(12.5))
					}
				})
				e.Tooltip(t)
				if e.Clicked() {
					g.panelTab = i
				}
			}
		})
		if view != nil {
			ui.WebView(c, view).Fill()
		}
	})
}

// panelIcon is the icon of a right-panel view.
func panelIcon(view string) string {
	switch {
	case view == "artifacts":
		return "box"
	case view == "tasks":
		return "list-tree"
	case view == "mcp":
		return "plug"
	case strings.Contains(view, "hall"):
		return "compass"
	case strings.Contains(view, "council"):
		return "users"
	case strings.Contains(view, "root"):
		return "target"
	case strings.Contains(view, "skill"):
		return "sparkles"
	case strings.Contains(view, "usage"):
		return "gauge"
	}
	return "panel-right"
}

func (g *gui) statusBar(c *ui.Context, snap snapshot) {
	ui.Row(c).Height(z(24)).Padding(0, 10).Gap(14).AlignItems(ui.Center).Background(colChrome).Children(func() {
		item := func(ico, s string, col ui.Color) {
			ui.Row(c.Key("sb-" + s)).Gap(5).AlignItems(ui.Center).Children(func() {
				if ico != "" {
					icon(c, ico, 13, col)
				}
				ui.Text(c, s).TextColor(col).FontSize(z(12))
			})
		}
		if snap.project.Name != "" {
			item("box", snap.project.Name, colMuted)
		}
		if s := snap.active; s != nil {
			item("folder", filepath.Base(s.Folder), colMuted)
			switch {
			case s.Worktree != "":
				item("git-branch", s.Branch+" ("+s.Worktree+")", colAccent)
			case s.Branch != "":
				item("git-branch", s.Branch, colMuted)
			}
			state := agentNames[s.Agent] + " · " + stateLabel(s.State)
			if n := g.svc.Sessions.Queued(s.ID); n > 0 {
				state += fmt.Sprintf(" · 佇列 %d", n)
			}
			item(agentIcon(s.Agent), state, stateColor(s.State))
		}
		if g.fontStatus != "" {
			item("", g.fontStatus, colAccent)
		}
		for _, t := range g.svc.UI.statusTexts() {
			item("", t, colDim)
		}
		ui.Row(c).Grow(1)
		g.usageItem(c)
	})
}

// usageItem is the status-bar usage meter: coloured by severity, hidden when
// there is no data, a click opens the 用量 right-panel view.
func (g *gui) usageItem(c *ui.Context) {
	g.mu.Lock()
	txt, sev := g.usageTxt, g.usageSev
	g.mu.Unlock()
	if txt == "" {
		return
	}
	col := colDim
	switch sev {
	case "ok":
		col = colOK
	case "warn":
		col = colWarn
	case "err":
		col = colErr
	}
	e := ui.Row(c.Key("sb-usage")).Gap(5).Padding(0, 4).Height(z(20)).AlignItems(ui.Center).Radius(4)
	if e.Hovered() {
		e.Background(colSurface)
	}
	e.Children(func() {
		icon(c, "gauge", 13, col)
		ui.Text(c, txt).TextColor(col).FontSize(z(12))
	})
	e.Tooltip("用量 (點擊開啟面板)")
	if e.Clicked() {
		g.showUsage()
	}
}

// showUsage opens the 用量 view of the right panel.
func (g *gui) showUsage() {
	_, views := g.panelTitles()
	for i, v := range views {
		if v == "usage" {
			g.panelOpen, g.panelTab = true, i
		}
	}
	g.invalidate()
}

// refreshUsage re-reads the status-bar meter text.
func (g *gui) refreshUsage() {
	txt, sev := UsageStatusText(), UsageStatusSeverity()
	g.mu.Lock()
	changed := txt != g.usageTxt || sev != g.usageSev
	g.usageTxt, g.usageSev = txt, sev
	g.mu.Unlock()
	if changed {
		g.invalidate()
	}
}

// watchNotify shows bus notifications (a headless task asking for permission,
// extension notices) as a toast.
func (g *gui) watchNotify() {
	if g.svc.Bus == nil {
		return
	}
	ch, cancel := g.svc.Bus.Subscribe(model.EvNotify)
	defer cancel()
	for ev := range ch {
		var n model.Notification
		if json.Unmarshal(ev.Data, &n) == nil && n.Text != "" {
			text := n.Text
			g.post(func() { g.toast = text })
			g.invalidate()
		}
	}
}

// watchUsage refreshes the meter every 30s and on every usage event.
func (g *gui) watchUsage() {
	var ch <-chan model.Event
	if g.svc.Bus != nil {
		c, cancel := g.svc.Bus.Subscribe(model.EvUsage)
		defer cancel()
		ch = c
	}
	g.refreshUsage()
	go g.watchNotify()
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case _, ok := <-ch:
			if !ok {
				ch = nil
			}
		}
		g.refreshUsage()
	}
}

// ---------------------------------------------------------------- new session dialog

func (g *gui) newSessionModal(c *ui.Context) {
	d := &g.dlg
	ui.Modal(c, &d.open, func() {
		plabels, pids := g.projectLabels()
		if len(plabels) == 0 {
			ui.Column(c).Padding(16).Gap(10).Width(z(420)).MaxWidthPercent(94).Children(func() {
				ui.Text(c, "進階新增分頁").FontSize(z(18)).Bold()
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
		agentID := resolveAgent(proj, g.st.DefaultAgent, g.agents)
		for _, a := range installedAgents(g.agents) {
			alabels = append(alabels, agentNames[a])
		}
		if len(alabels) == 0 {
			alabels = []string{agentNames[agentID]}
		}
		if !contains(alabels, d.agent) {
			d.agent = agentNames[agentID]
			if !contains(alabels, d.agent) {
				d.agent = alabels[0]
			}
		}
		for _, a := range model.AllAgents {
			if agentNames[a] == d.agent {
				agentID = a
			}
		}
		dir := ""
		for i, l := range flabels {
			if l == d.folder {
				dir = proj.Folders[i].Path
			}
		}
		mchoices := g.modelChoices(agentID, dir, "", "")
		mlabels := choiceLabels(mchoices)
		d.model = choiceLabel(mchoices, d.model)
		// The dialog never outgrows the window: the fields scroll, the title
		// and the buttons stay.
		ui.Column(c).Padding(16).Gap(10).Width(z(500)).MaxWidthPercent(94).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				icon(c, "square-pen", 18, colAccent)
				ui.Text(c, "進階新增分頁").FontSize(z(18)).Bold()
			})
			ui.Scroll(c).MaxHeightPercent(68).Gap(10).Children(func() {
				field := func(label string, body func()) {
					ui.Row(c.Key(label)).Gap(10).AlignItems(ui.Center).Children(func() {
						ui.Text(c, label).Width(z(72)).TextColor(colMuted)
						body()
					})
				}
				field("專案", func() { ui.Select(c, &d.project, plabels).Grow(1) })
				field("資料夾", func() { ui.Select(c, &d.folder, flabels).Grow(1) })
				field("Agent", func() { ui.Select(c, &d.agent, alabels).Grow(1) })
				field("模型", func() { ui.Select(c, &d.model, mlabels).Grow(1) })
				field("任務名稱", func() { ui.TextInput(c, &d.title).Grow(1).Placeholder("例如: 併發登出") })
				field("初始提示", func() { ui.TextArea(c, &d.prompt).Grow(1).Height(z(70)) })
				field("隔離", func() {
					ui.Switch(c, &d.isolate).Disabled(!folderIsGit)
					txt := "在新的 git worktree 工作 (以任務命名)"
					if !folderIsGit {
						txt = "此資料夾不是 git 儲存庫"
					}
					ui.Text(c, txt).TextColor(colMuted)
				})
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

// ---------------------------------------------------------------- project settings

// projectSettings is the project settings dialog: default agent and model of
// the project, and the global default agent.
type projectSettings struct {
	open                   bool
	id                     model.ID
	agent                  string // "" label = follow global
	model                  string
	global                 string
	uiPct, termPct, outPct string
}

const followGlobalLabel = "跟隨全域設定"

func (g *gui) openProjectSettings() {
	p, ok := g.svc.Projects.Get(g.activeProject)
	if !ok {
		g.toast = "請先選擇專案"
		return
	}
	g.pdlg = projectSettings{open: true, id: p.ID, agent: followGlobalLabel, model: defaultModelLabel}
	if p.DefaultAgent != "" {
		g.pdlg.agent = agentNames[p.DefaultAgent]
	}
	if p.DefaultModel != "" {
		g.pdlg.model = p.DefaultModel
	}
	g.pdlg.global = agentNames[resolveAgent(model.Project{}, g.st.DefaultAgent, g.agents)]
	g.pdlg.uiPct, g.pdlg.termPct, g.pdlg.outPct = pctLabel(g.st.UIScale), pctLabel(g.st.TermScale), pctLabel(g.st.OutScale)
	g.invalidate()
}

// projectDefaulter is implemented by the real projects store.
type projectDefaulter interface {
	SetDefaults(id model.ID, agent model.AgentID, mdl string) (model.Project, error)
}

func (g *gui) saveProjectSettings() {
	d := &g.pdlg
	for _, a := range model.AllAgents {
		if agentNames[a] == d.global {
			g.st.DefaultAgent = a
		}
	}
	g.st.UIScale, g.st.TermScale, g.st.OutScale = parsePct(d.uiPct), parsePct(d.termPct), parsePct(d.outPct)
	g.st.save()
	g.applyScale()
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
			g.toast = "無法儲存專案設定: " + err.Error()
			return
		}
	}
	d.open = false
	g.toast = "已儲存專案設定"
}

func (g *gui) projectSettingsModal(c *ui.Context) {
	d := &g.pdlg
	ui.Modal(c, &d.open, func() {
		p, _ := g.svc.Projects.Get(d.id)
		alabels := []string{followGlobalLabel}
		var glabels []string
		for _, a := range installedAgents(g.agents) {
			alabels = append(alabels, agentNames[a])
			glabels = append(glabels, agentNames[a])
		}
		if len(glabels) == 0 {
			glabels = []string{agentNames[model.AgentClaude]}
		}
		if !contains(glabels, d.global) {
			d.global = glabels[0]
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
		ui.Column(c).Padding(16).Gap(10).Width(z(440)).MaxWidthPercent(94).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				icon(c, "settings", 18, colAccent)
				ui.Text(c, "設定: "+p.Name).FontSize(z(18)).Bold()
			})
			field := func(label string, body func()) {
				ui.Row(c.Key(label)).Gap(10).AlignItems(ui.Center).Children(func() {
					ui.Text(c, label).Width(z(96)).TextColor(colMuted)
					body()
				})
			}
			field("預設 Agent", func() { ui.Select(c, &d.agent, alabels).Grow(1) })
			field("預設模型", func() { ui.Select(c, &d.model, mlabels).Grow(1).Disabled(d.agent == followGlobalLabel) })
			ui.Divider(c)
			field("全域預設 Agent", func() { ui.Select(c, &d.global, glabels).Grow(1) })
			ui.Text(c, "新分頁 (+ 與 Ctrl+Shift+T) 會用專案的預設 Agent,沒有設定時用全域預設。").TextColor(colDim).FontSize(z(12))
			ui.Divider(c)
			pl := pctLabels()
			field("介面縮放", func() { ui.Select(c, &d.uiPct, pl).Grow(1) })
			field("終端機字級", func() { ui.Select(c, &d.termPct, pl).Grow(1) })
			field("輸出文字", func() { ui.Select(c, &d.outPct, pl).Grow(1) })
			ui.Text(c, "介面縮放: Ctrl+= / Ctrl+- / Ctrl+0 (任何焦點都有效,含終端機與面板)。").TextColor(colDim).FontSize(z(12))
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					d.open = false
				}
				if ui.PrimaryButton(c, "儲存").Clicked() {
					g.saveProjectSettings()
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

// selectWidth sizes a dropdown (unscaled px) to its widest label or current
// value plus room for the chevron, within [lo, hi].
func selectWidth(opts []string, cur string, lo, hi float32) float32 {
	w := textWidth(cur)
	for _, o := range opts {
		w = max(w, textWidth(o))
	}
	return min(max(w+44, lo), hi)
}

// textWidth estimates the 13px UI text width: CJK runes are wide.
func textWidth(s string) float32 {
	var w float32
	for _, r := range s {
		if r >= 0x2E80 {
			w += 13.5
		} else {
			w += 7.2
		}
	}
	return w
}
