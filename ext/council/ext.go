package council

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ExtID is the extension id; ViewBoard / ViewHall are the panel and tab ids and
// the targets of Host.UI().Post.
const (
	ExtID     = "ext.council"
	ViewBoard = "council.board"
	ViewHall  = "council.hall"
	statusID  = "council"
	// KindCouncil is the artifact kind of the final report.
	KindCouncil model.ArtifactKind = "council"
)

//go:embed web/*
var webFS embed.FS

// Page <-> Go message shapes
//
// Pages call Go with  window.mygo.call("cce.ext", {ext:"ext.council", method, params})
// and the core forwards it to Extension.HandleUI (see ViewHandler). Methods:
//
//	list                                  -> [Summary]
//	get      {id}                         -> State            (id empty: latest)
//	start    {problem, context, files[], models[], maxRounds, focus[], project} -> {id}
//	stop     {id}                         -> {ok}
//	retire   {id, seat}                   -> {ok}              (seat is skipped from the next round on)
//	addSeat  {id, seat:Seat}              -> {ok}
//	send     {id}                         -> {ok}              (types the final report back into the caller's session)
//	export   {id}                         -> {markdown}
//	fromSession {session, project, selection} -> {ok}      (builds a prefill and posts it to the panel)
//	takePrefill                           -> Prefill|null  (a prefill posted before the panel loaded)
//
// Go -> page, through Host.UI().Post(ViewBoard|ViewHall, msg); msg is one of
//
//	{type:"snapshot", state:State}        full state after every phase change
//	{type:"event", id, event:Event}       one transcript event (typing/streaming feel)
//	{type:"list", councils:[Summary]}     on council.open and when a council starts/ends
//	{type:"prefill", prefill:Prefill}     council.fromSession: fill the new-council form
//
// Pages must also work when opened as an artifact (window.cce.artifact, whose
// "council.json" file is a State) and in a plain browser with sample data.

// ViewHandler is the optional extension interface the core uses to serve the
// pages' "cce.ext" calls.
type ViewHandler interface {
	HandleUI(ctx context.Context, h extapi.Host, method string, params json.RawMessage) (any, error)
}

// Summary is a one-line view of a council for lists and council_status.
type Summary struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	Outcome   string    `json:"outcome,omitempty"`
	Round     int       `json:"round"`
	MaxRounds int       `json:"maxRounds"`
	Phase     string    `json:"phase"`
	Majors    []int     `json:"majors"`
	Minors    []int     `json:"minors"`
	Seats     int       `json:"seats"`
	Tokens    int       `json:"tokens"`
	Artifact  model.ID  `json:"artifact,omitempty"`
	Project   model.ID  `json:"project,omitempty"`
	Updated   time.Time `json:"updated"`
}

func summarize(st State) Summary {
	s := Summary{ID: st.ID, Title: st.Title, Status: st.Status, Outcome: st.Outcome, Round: st.Round, MaxRounds: st.MaxRounds,
		Phase: st.Phase, Seats: len(st.Seats), Tokens: st.Usage.Total(), Artifact: st.Artifact, Project: st.Project, Updated: st.Updated,
		Majors: []int{}, Minors: []int{}}
	for _, r := range st.Rounds {
		if r.Phase == "done" {
			s.Majors = append(s.Majors, r.Majors)
			s.Minors = append(s.Minors, r.Minors)
		}
	}
	return s
}

type run struct {
	id     string
	dir    string
	engine *Engine
	cancel context.CancelFunc
	done   chan struct{}

	mu    sync.Mutex
	state State // latest snapshot (also what is persisted)
}

func (r *run) snapshot() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// Ext is the council extension.
type Ext struct {
	mu     sync.Mutex
	runs   map[string]*run
	order  []string
	host   extapi.Host
	root   context.Context
	cancel context.CancelFunc
}

// New returns the extension.
func New() *Ext { return &Ext{runs: map[string]*run{}} }

var _ extapi.Extension = (*Ext)(nil)
var _ ViewHandler = (*Ext)(nil)
var _ extapi.ViewHandler = (*Ext)(nil)

// HandleView implements extapi.ViewHandler: the pages' calls arrive as
// cce.Call("ext.call", {ext, view, method, args}) and are served by HandleUI.
func (x *Ext) HandleView(ctx context.Context, h extapi.Host, view, method string, args json.RawMessage) (any, error) {
	return x.HandleUI(ctx, h, method, args)
}

// Manifest implements extapi.Extension.
func (x *Ext) Manifest() extapi.Manifest {
	board, hall, artifact := pageAssets("board.html"), pageAssets("hall.html"), pageAssets("board.html")
	return extapi.Manifest{
		ID: ExtID, Name: "議會", Version: "0.1.0", Builtin: true,
		Description: "多模型對抗式議會審查：動態席次、邊界鎖、輪次收斂、防膠著。",
		Permissions: []extapi.Permission{extapi.PermCallModels, extapi.PermReadProject, extapi.PermWriteArtifacts},
		Contributes: extapi.Contributes{
			Commands: []extapi.Command{
				{ID: "council.start", Title: "議會：以選取文字開議會", Keybinding: "Ctrl+Shift+K", Run: x.cmdStart},
				{ID: "council.open", Title: "議會：開啟議會面板", Run: x.cmdOpen},
				{ID: "council.fromSession", Title: "以目前對話開議會", Keybinding: "Ctrl+Shift+G", Run: x.cmdFromSession},
			},
			MCPTools: x.mcpTools(),
			ArtifactKinds: []extapi.ArtifactKind{
				{Kind: KindCouncil, Title: "議會報告", Assets: artifact, Entry: "board.html"},
			},
			Panels:      []extapi.Panel{{ID: ViewBoard, Title: "議會", Icon: "people", Assets: board, Entry: "board.html"}},
			Tabs:        []extapi.Tab{{ID: ViewHall, Title: "議會議場", Icon: "people", Assets: hall, Entry: "hall.html"}},
			StatusItems: []extapi.StatusItem{{ID: statusID, Title: "議會"}},
			Settings:    json.RawMessage(settingsSchema),
		},
	}
}

const settingsSchema = `{"type":"object","properties":{
"chair":{"type":"string","default":"claude:opus","description":"主席模型 agent:model"},
"seatModels":{"type":"array","items":{"type":"string"},"default":["claude:sonnet","codex:","grok:"],"description":"席次輪流使用的模型"},
"rounds":{"type":"integer","default":3},
"deadlockRounds":{"type":"integer","default":2},
"minorThreshold":{"type":"integer","default":2},
"maxParallel":{"type":"integer","default":4},
"callTimeoutSec":{"type":"integer","default":300},
"tokenBudget":{"type":"integer","default":400000},
"lateEntryTags":{"type":"array","items":{"type":"string"},"default":["art","copy","brand"]}}}`

// pageAssets inlines the shared css/js so a page works with any asset server.
func pageAssets(entry string) map[string][]byte {
	read := func(n string) string { b, _ := webFS.ReadFile("web/" + n); return string(b) }
	page := read(entry)
	page = strings.Replace(page, "/*{{CSS}}*/", read("common.css"), 1)
	page = strings.Replace(page, "/*{{JS}}*/", read("common.js"), 1)
	return map[string][]byte{entry: []byte(page)}
}

// Activate implements extapi.Extension; it loads councils persisted earlier.
func (x *Ext) Activate(ctx context.Context, h extapi.Host) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.host = h
	x.root, x.cancel = context.WithCancel(context.Background())
	entries, _ := os.ReadDir(h.Storage())
	for _, en := range entries {
		if !en.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(h.Storage(), en.Name(), "state.json"))
		if err != nil {
			continue
		}
		var st State
		if json.Unmarshal(b, &st) != nil || st.ID == "" {
			continue
		}
		if st.Status == StatusRunning || st.Status == StatusPlanning {
			st.Status, st.Outcome, st.Error = StatusStopped, OutcomeStopped, "cc-engine 結束時議會尚未完成"
		}
		r := &run{id: st.ID, dir: filepath.Join(h.Storage(), en.Name()), done: make(chan struct{}), state: st}
		close(r.done)
		x.runs[st.ID] = r
		x.order = append(x.order, st.ID)
	}
	sort.Slice(x.order, func(i, j int) bool { return x.runs[x.order[i]].state.Created.Before(x.runs[x.order[j]].state.Created) })
	return nil
}

// Deactivate implements extapi.Extension; running councils are cancelled.
func (x *Ext) Deactivate() error {
	x.mu.Lock()
	cancel := x.cancel
	var runs []*run
	for _, r := range x.runs {
		runs = append(runs, r)
	}
	x.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, r := range runs {
		select {
		case <-r.done:
		case <-time.After(5 * time.Second):
		}
	}
	return nil
}

// ---------------------------------------------------------------- start

// StartArgs are the inputs of council_start and the "start" page method.
type StartArgs struct {
	Problem    string           `json:"problem"`
	Context    string           `json:"context"`
	Files      []string         `json:"files"`
	Models     []model.ModelRef `json:"models"`
	MaxRounds  int              `json:"max_rounds"`
	MaxRounds2 int              `json:"maxRounds"`
	Focus      []string         `json:"focus"`
	Project    model.ID         `json:"project"`
	Title      string           `json:"title"`
	Session    model.ID         `json:"session"` // originating session (the caller), set by prefilled forms
}

func (x *Ext) start(h extapi.Host, caller model.ID, a StartArgs) (string, error) {
	if strings.TrimSpace(a.Problem) == "" {
		return "", errors.New("problem is required")
	}
	if a.MaxRounds == 0 {
		a.MaxRounds = a.MaxRounds2
	}
	var cfg Config
	_ = h.Settings(&cfg)
	for _, m := range a.Models {
		if !validModelRef(string(m)) {
			return "", fmt.Errorf("invalid model ref %q (want agent:model)", m)
		}
	}
	if cfg.Chair != "" && !validModelRef(string(cfg.Chair)) {
		cfg.Chair = ""
	}
	cfg.SeatModels = x.defaultSeatModels(h, cfg.SeatModels)

	project := a.Project
	if project == "" && caller != "" {
		if s, ok := h.Sessions().Get(caller); ok {
			project = s.Project
		}
	}
	var folders []string
	if project != "" {
		if p, ok := h.Projects().Get(project); ok {
			for _, f := range p.Folders {
				folders = append(folders, f.Path)
			}
		}
	}
	grounding := loadGrounding(a.Files, folders)

	id := string(model.NewID("c"))
	dir := filepath.Join(h.Storage(), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	eng := NewEngine(cfg, func(ctx context.Context, req extapi.CompleteRequest) (extapi.CompleteResponse, error) {
		return h.Agents().Complete(ctx, req)
	})
	x.mu.Lock()
	rctx, cancel := context.WithCancel(x.root)
	x.mu.Unlock()
	r := &run{id: id, dir: dir, engine: eng, cancel: cancel, done: make(chan struct{})}
	r.state = State{ID: id, Title: a.Title, Problem: a.Problem, Status: StatusPlanning, Project: project, Caller: caller, Created: time.Now(), Updated: time.Now()}
	x.mu.Lock()
	x.runs[id] = r
	x.order = append(x.order, id)
	x.mu.Unlock()

	transcript, _ := os.OpenFile(filepath.Join(dir, "transcript.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	var tmu sync.Mutex
	eng.OnEvent = func(ev Event) {
		if transcript != nil {
			if b, err := json.Marshal(ev); err == nil {
				tmu.Lock()
				_, _ = transcript.Write(append(b, '\n'))
				tmu.Unlock()
			}
		}
		x.post(h, map[string]any{"type": "event", "id": id, "event": ev})
	}
	eng.OnState = func(st State) {
		st.ID, st.Project, st.Caller = id, project, caller
		st.Created = r.state.Created
		r.mu.Lock()
		st.Artifact = r.state.Artifact
		r.state = st
		r.mu.Unlock()
		saveState(dir, st)
		x.post(h, map[string]any{"type": "snapshot", "state": st})
		h.UI().SetStatus(statusID, statusText(st))
	}
	prob := Problem{Title: a.Title, Text: a.Problem, Context: a.Context, Grounding: grounding, Files: a.Files,
		Folders: folders, Models: a.Models, MaxRounds: a.MaxRounds, Focus: a.Focus}
	go func() {
		defer close(r.done)
		defer cancel()
		st, err := eng.Run(rctx, prob)
		st.ID, st.Project, st.Caller = id, project, caller
		st.Created = r.snapshot().Created
		if transcript != nil {
			_ = transcript.Close()
		}
		_ = os.WriteFile(filepath.Join(dir, "final.md"), []byte(st.Final), 0o644)
		if st.Final != "" && st.Status != StatusStopped {
			st.Artifact = x.createArtifact(rctx, h, st)
		}
		r.mu.Lock()
		r.state = st
		r.mu.Unlock()
		saveState(dir, st)
		x.post(h, map[string]any{"type": "snapshot", "state": st})
		x.postList(h)
		h.UI().SetStatus(statusID, "")
		lvl, txt := "info", "議會完成：「"+st.Title+"」"+" · "+outcomeText(&st)
		if err != nil {
			lvl, txt = "error", "議會失敗：「"+st.Title+"」"+err.Error()
		}
		h.UI().Notify(model.Notification{Level: lvl, Text: txt, Ref: st.Artifact})
	}()
	x.postList(h)
	return id, nil
}

func statusText(st State) string {
	if st.Status != StatusRunning && st.Status != StatusPlanning {
		return ""
	}
	return fmt.Sprintf("議會 R%d/%d · %s", st.Round, st.MaxRounds, st.Phase)
}

func saveState(dir string, st State) {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	tmp := filepath.Join(dir, "state.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, filepath.Join(dir, "state.json"))
	}
}

func (x *Ext) post(h extapi.Host, msg any) {
	_ = h.UI().Post(ViewBoard, msg)
	_ = h.UI().Post(ViewHall, msg)
}

func (x *Ext) postList(h extapi.Host) {
	x.post(h, map[string]any{"type": "list", "councils": x.list()})
}

func (x *Ext) createArtifact(ctx context.Context, h extapi.Host, st State) model.ID {
	state, _ := json.Marshal(st)
	md := []byte(st.Final)
	a, err := h.Artifacts().Create(context.WithoutCancel(ctx), model.Artifact{
		Kind: KindCouncil, Title: "議會報告：" + st.Title, Project: st.Project, Session: st.Caller,
		Versions: []model.ArtifactVersion{{N: 1, Author: ExtID, Note: outcomeText(&st), Created: time.Now(),
			Files: map[string][]byte{"index": md, "final.md": md, "council.json": state}}},
	})
	if err != nil {
		h.Log().Warn("council: create artifact", "err", err)
		return ""
	}
	return a.ID
}

// defaultSeatModels mixes agents: configured models filtered by what is
// installed and not logged out; if that leaves nothing, every usable agent.
func (x *Ext) defaultSeatModels(h extapi.Host, configured []model.ModelRef) []model.ModelRef {
	infos, err := h.Agents().List(context.Background())
	usable := map[model.AgentID]bool{}
	if err == nil {
		for _, a := range infos {
			if a.Installed && a.LoggedIn != "no" {
				usable[a.ID] = true
			}
		}
	}
	if len(configured) == 0 {
		configured = Config{}.withDefaults().SeatModels
	}
	var out []model.ModelRef
	for _, m := range configured {
		ag, _, _ := strings.Cut(string(m), ":")
		if err != nil || usable[model.AgentID(ag)] {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		for _, id := range model.AllAgents {
			if usable[id] {
				out = append(out, model.ModelRef(string(id)+":"))
			}
		}
	}
	if len(out) == 0 {
		out = []model.ModelRef{"claude:sonnet"}
	}
	return out
}

const (
	maxGroundFile  = 24 << 10
	maxGroundTotal = 96 << 10
)

// loadGrounding reads grounding files (relative paths are looked up in every
// project folder) and shallow-lists directories.
func loadGrounding(files, folders []string) string {
	var b strings.Builder
	resolve := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		for _, f := range folders {
			c := filepath.Join(f, p)
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
		return p
	}
	add := func(path string) {
		if b.Len() >= maxGroundTotal {
			return
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		if len(data) > maxGroundFile {
			data = append(data[:maxGroundFile], []byte("\n...(truncated)")...)
		}
		fmt.Fprintf(&b, "### %s\n%s\n\n", path, data)
	}
	for _, f := range files {
		p := resolve(f)
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !st.IsDir() {
			add(p)
			continue
		}
		ents, _ := os.ReadDir(p)
		for _, en := range ents {
			if !en.IsDir() {
				add(filepath.Join(p, en.Name()))
			}
		}
	}
	return b.String()
}

// ---------------------------------------------------------------- queries

func (x *Ext) get(id string) (*run, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if id == "" && len(x.order) > 0 {
		id = x.order[len(x.order)-1]
	}
	r, ok := x.runs[id]
	return r, ok
}

func (x *Ext) list() []Summary {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]Summary, 0, len(x.order))
	for i := len(x.order) - 1; i >= 0; i-- {
		out = append(out, summarize(x.runs[x.order[i]].snapshot()))
	}
	return out
}

// ---------------------------------------------------------------- commands

func (x *Ext) cmdStart(ctx context.Context, h extapi.Host, c extapi.CommandContext) error {
	text := strings.TrimSpace(c.Selection)
	if text == "" {
		h.UI().Notify(model.Notification{Level: "warn", Text: "請先選取要交給議會的問題文字，或在議會面板輸入問題。"})
		return x.cmdOpen(ctx, h, c)
	}
	_, err := x.start(h, c.Session, StartArgs{Problem: text, Project: c.Project})
	if err == nil {
		h.UI().Notify(model.Notification{Level: "info", Text: "議會已開始，席次自動建立中。"})
	}
	return err
}

func (x *Ext) cmdOpen(ctx context.Context, h extapi.Host, c extapi.CommandContext) error {
	x.post(h, map[string]any{"type": "list", "councils": x.list(), "open": true})
	if r, ok := x.get(""); ok {
		x.post(h, map[string]any{"type": "snapshot", "state": r.snapshot()})
	}
	return nil
}

// ---------------------------------------------------------------- MCP

func (x *Ext) mcpTools() []extapi.MCPTool {
	return []extapi.MCPTool{
		{Name: "start", Description: "Start an adversarial multi-model council review of a problem. Seats are created automatically. Returns the council id immediately; poll council_status and read council_result.",
			InputSchema: json.RawMessage(`{"type":"object","required":["problem"],"properties":{
"problem":{"type":"string","description":"What the council must decide or review"},
"context":{"type":"string","description":"Background the seats need"},
"files":{"type":"array","items":{"type":"string"},"description":"Grounding files or directories (relative paths are looked up in every project folder); seats may cite only these"},
"models":{"type":"array","items":{"type":"string"},"description":"Seat models as agent:model, e.g. claude:sonnet, codex:"},
"max_rounds":{"type":"integer","description":"Round limit (default 3)"},
"focus":{"type":"array","items":{"type":"string"},"description":"Per-round focus agenda; the last entry repeats"}}}`),
			Handle: func(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
				var a StartArgs
				if err := json.Unmarshal(in, &a); err != nil {
					return nil, err
				}
				id, err := x.start(h, caller, a)
				if err != nil {
					return nil, err
				}
				return map[string]any{"id": id, "status": StatusPlanning, "hint": "poll council_status {id}, then council_result {id}"}, nil
			}},
		{Name: "status", Description: "Progress of a council (round, phase, major/minor per round, seats, tokens). Without id lists all councils.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
			Handle: func(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
				var a struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(in, &a)
				if a.ID == "" {
					return map[string]any{"councils": x.list()}, nil
				}
				r, ok := x.get(a.ID)
				if !ok {
					return nil, fmt.Errorf("unknown council %q", a.ID)
				}
				st := r.snapshot()
				seats := make([]map[string]any, 0, len(st.Seats))
				for _, s := range st.Seats {
					seats = append(seats, map[string]any{"id": s.ID, "name": s.Name, "model": s.Model, "status": s.Status, "entryRound": s.EntryRound, "origin": s.Origin})
				}
				open := 0
				for _, i := range st.Issues {
					if i.Status != IssueResolved && i.MergedInto == "" {
						open++
					}
				}
				return map[string]any{"summary": summarize(st), "seats": seats, "openIssues": open, "error": st.Error}, nil
			}},
		{Name: "result", Description: "Final report of a finished council (markdown). While it still runs, returns its status; wait_seconds (max 50) blocks until it finishes.",
			InputSchema: json.RawMessage(`{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"wait_seconds":{"type":"integer"}}}`),
			Handle: func(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
				var a struct {
					ID   string `json:"id"`
					Wait int    `json:"wait_seconds"`
				}
				if err := json.Unmarshal(in, &a); err != nil {
					return nil, err
				}
				r, ok := x.get(a.ID)
				if !ok {
					return nil, fmt.Errorf("unknown council %q", a.ID)
				}
				if a.Wait > 0 {
					if a.Wait > 50 {
						a.Wait = 50
					}
					select {
					case <-r.done:
					case <-ctx.Done():
					case <-time.After(time.Duration(a.Wait) * time.Second):
					}
				}
				st := r.snapshot()
				if st.Status == StatusRunning || st.Status == StatusPlanning {
					return map[string]any{"finished": false, "summary": summarize(st)}, nil
				}
				return map[string]any{"finished": true, "outcome": st.Outcome, "markdown": st.Final, "artifact": st.Artifact, "summary": summarize(st), "error": st.Error}, nil
			}},
	}
}

// ---------------------------------------------------------------- page API

// HandleUI serves the pages' calls (see the message shapes above).
func (x *Ext) HandleUI(ctx context.Context, h extapi.Host, method string, params json.RawMessage) (any, error) {
	var p struct {
		ID   string          `json:"id"`
		Seat json.RawMessage `json:"seat"`
	}
	_ = json.Unmarshal(params, &p)
	switch method {
	case "list":
		return x.list(), nil
	case "get":
		r, ok := x.get(p.ID)
		if !ok {
			return nil, errors.New("no council")
		}
		return r.snapshot(), nil
	case "start":
		var a StartArgs
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		id, err := x.start(h, a.Session, a)
		return map[string]string{"id": id}, err
	case "fromSession":
		var a struct {
			Session   model.ID `json:"session"`
			Project   model.ID `json:"project"`
			Selection string   `json:"selection"`
		}
		_ = json.Unmarshal(params, &a)
		return map[string]bool{"ok": true}, x.fromSession(h, a.Session, a.Project, a.Selection)
	case "takePrefill":
		return takePrefill(), nil
	case "export":
		r, ok := x.get(p.ID)
		if !ok {
			return nil, errors.New("no council")
		}
		return map[string]string{"markdown": r.snapshot().Final}, nil
	case "send":
		r, ok := x.get(p.ID)
		if !ok {
			return nil, errors.New("no council")
		}
		st := r.snapshot()
		if st.Caller == "" {
			return nil, errors.New("this council was not started from a session")
		}
		return map[string]bool{"ok": true}, h.Sessions().Send(st.Caller, "議會定稿（"+st.Title+"）：\n\n"+st.Final, true)
	case "stop", "retire", "addSeat":
		r, ok := x.get(p.ID)
		if !ok || r.engine == nil {
			return nil, errors.New("council is not running")
		}
		switch method {
		case "stop":
			r.cancel()
			return map[string]bool{"ok": true}, nil
		case "retire":
			var a struct {
				Seat string `json:"seat"`
			}
			_ = json.Unmarshal(params, &a)
			return map[string]bool{"ok": r.engine.RetireSeat(a.Seat)}, nil
		default:
			var s Seat
			if err := json.Unmarshal(p.Seat, &s); err != nil {
				return nil, err
			}
			return map[string]bool{"ok": true}, r.engine.AddSeat(s)
		}
	}
	return nil, fmt.Errorf("unknown method %q", method)
}
