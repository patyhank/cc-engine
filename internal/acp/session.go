package acp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/mcpconf"
	"github.com/patyhank/cc-engine/pkg/model"
)

// cancelGrace is how long a cancelled turn may take to wind down before the
// prompt call is abandoned.
const cancelGrace = 8 * time.Second

// Options configure a Session host.
type Options struct {
	Session model.ID
	Agent   model.AgentID
	Output  core.Output // conversation sink (may be nil)
	Bus     core.Bus    // state/usage/approval events (may be nil)
	Log     *slog.Logger
	Now     func() time.Time
	Version string // cc-engine version for clientInfo

	// OnState reports idle / working / blocked / done / error (may be nil).
	OnState func(model.SessionState)
	// OnExit is called when the agent process ended without Close (may be nil).
	OnExit func(code int)
	// OnAgentRef receives the agent's own session id once known (for resume).
	OnAgentRef func(id string)
	// OnTurnEnd is called when a turn ended and nothing is queued: the stop
	// reason ("end_turn", "cancelled", ... or "error") and the error, if any.
	OnTurnEnd func(stop string, err error)
	// AutoApprove answers permission requests itself (allow once), for
	// headless tasks nobody is watching.
	AutoApprove bool
	// OnPermission reports a request that waits for the user (resolved false)
	// and, later, its resolution (resolved true; chosen "" when cancelled).
	OnPermission func(v PermissionView, resolved bool, chosen string)
	// ReadRoots are extra read-only roots (the attachments directory).
	ReadRoots []string
}

// Session hosts one ACP agent: the process, the protocol client, the queue of
// prompts, pending permission requests and the published conversation.
type Session struct {
	o   Options
	log *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc

	mapMu  sync.Mutex // serialises Mapper use and Output appends
	mapper *Mapper

	client *Client
	conn   *Conn
	fs     *FS
	terms  *Terminals
	spec   core.ACPSpec
	dir    string

	mu          sync.Mutex
	sid         string
	state       model.SessionState
	turn        bool
	cancelling  bool
	promptStop  context.CancelFunc
	queue       []queued
	perms       map[string]*pendingPerm
	st          State
	closing     bool
	ended       bool
	firstPrompt bool
	lastText    string
	lastStop    string

	stderr   *ringLog
	starting sync.Mutex // held while Start/StartIO run; Close waits for it
	proc     *exec.Cmd
	stdin    io.Closer
	cleanup  func()
	doneOnce sync.Once
	done     chan struct{}
}

type queued struct {
	text      string
	images    []string
	files     []string
	interrupt bool
}

type pendingPerm struct {
	view PermissionView
	ch   chan string
	item model.OutputItem
}

// PermissionView is a pending permission request as the UI sees it.
type PermissionView struct {
	ID      string             `json:"id"`
	Title   string             `json:"title"`
	Kind    string             `json:"kind,omitempty"`
	Detail  string             `json:"detail,omitempty"`
	Options []PermissionOption `json:"options"`
}

// ModelChoice is one selectable model.
type ModelChoice struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// State is the snapshot behind acp.state.
type State struct {
	Session   model.ID           `json:"session"`
	AgentRef  string             `json:"agentRef,omitempty"`
	State     model.SessionState `json:"state"`
	Turn      bool               `json:"turn"`
	Queued    int                `json:"queued"`
	Queue     []string           `json:"queue,omitempty"`
	Commands  []Command          `json:"commands"`
	Modes     []SessionMode      `json:"modes"`
	Mode      string             `json:"mode,omitempty"`
	Models    []ModelChoice      `json:"models"`
	Model     string             `json:"model,omitempty"`
	Config    []ConfigOption     `json:"config,omitempty"`
	Usage     *model.Usage       `json:"usage,omitempty"`
	Pending   []PermissionView   `json:"pending"`
	Title     string             `json:"title,omitempty"`
	AgentName string             `json:"agentName,omitempty"`
	Images    bool               `json:"images"`
	Ended     bool               `json:"ended"`
	Error     string             `json:"error,omitempty"`
}

// NewSession creates an unstarted host.
func NewSession(o Options) *Session {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Session{
		o: o, log: o.Log.With("acp", string(o.Session)), ctx: ctx, cancel: cancel,
		perms: map[string]*pendingPerm{}, stderr: newRingLog(200), done: make(chan struct{}),
		state: model.StateIdle, firstPrompt: true,
	}
	s.st.Session = o.Session
	return s
}

// ---------------------------------------------------------------- start

// Start spawns plan.Argv (an ACP server over stdio), negotiates the protocol,
// creates or loads the session and sends plan.ACP.Prompt if set.
func (s *Session) Start(ctx context.Context, plan core.LaunchPlan) error {
	s.starting.Lock()
	defer s.starting.Unlock()
	if len(plan.Argv) == 0 {
		return errors.New("acp: empty launch plan")
	}
	cmd := exec.Command(plan.Argv[0], plan.Argv[1:]...)
	cmd.Dir = plan.Dir
	cmd.Env = append(os.Environ(), plan.Env...)
	prepare(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if s.ctx.Err() != nil {
		return context.Canceled
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("acp: start %s: %w", plan.Argv[0], err)
	}
	s.proc = cmd
	go s.stderr.copyFrom(errPipe, s.log)
	if err := s.startIO(ctx, out, in, plan); err != nil {
		return err
	}
	go func() {
		<-s.conn.Done()
		waited := make(chan error, 1)
		go func() { waited <- cmd.Wait() }()
		var werr error
		select {
		case werr = <-waited:
		case <-time.After(3 * time.Second):
			killTree(cmd.Process)
			werr = <-waited
		}
		s.procExited(werr)
	}()
	return nil
}

// StartIO runs the protocol over an existing stream pair (tests, in-process
// agents). w is closed by Close.
func (s *Session) StartIO(ctx context.Context, r io.Reader, w io.WriteCloser, plan core.LaunchPlan) error {
	s.starting.Lock()
	defer s.starting.Unlock()
	return s.startIO(ctx, r, w, plan)
}

func (s *Session) startIO(ctx context.Context, r io.Reader, w io.WriteCloser, plan core.LaunchPlan) (err error) {
	if plan.ACP != nil {
		s.spec = *plan.ACP
	}
	s.cleanup = plan.Cleanup
	s.stdin = w
	s.dir = plan.Dir
	roots := append([]string{plan.Dir}, s.spec.ExtraDirs...)
	s.fs = NewFS(roots, s.o.ReadRoots...)
	s.terms = NewTerminals(s.fs, plan.Dir)
	s.terms.OnExit = s.terminalExited
	s.mapper = NewMapper(s.o.Session, plan.Dir)
	s.mapper.Now = s.o.Now
	s.mapper.TerminalOutput = s.terms.Text
	s.conn = NewConn(r, w, s, s.log)
	s.client = NewClient(s.conn)
	go func() { _ = s.conn.Serve() }()
	defer func() {
		if err != nil {
			s.shutdown()
		}
	}()

	ictx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	if err = s.client.Initialize(ictx, s.o.Version); err != nil {
		return s.startErr("initialize", err)
	}
	s.mu.Lock()
	s.st.AgentName = ""
	if s.client.Info != nil {
		s.st.AgentName = s.client.Info.Title
		if s.st.AgentName == "" {
			s.st.AgentName = s.client.Info.Name
		}
	}
	s.st.Images = s.client.Caps.PromptCapabilities.Image
	s.mu.Unlock()

	servers := mcpServers(s.spec.MCP, s.client.Caps, func(name, reason string) {
		s.log.Warn("acp: MCP server not sent", "server", name, "reason", reason)
		mcpconf.SetStatus(s.spec.Session, name, mcpconf.StatusSkipped, reason)
	})
	var setup SessionSetup
	if s.spec.Resume != "" && s.client.Caps.LoadSession {
		s.mapMu.Lock()
		s.mapper.Replay = true
		s.mapMu.Unlock()
		setup, err = s.client.LoadSession(ictx, s.spec.Resume, plan.Dir, s.spec.ExtraDirs, servers)
		s.mapMu.Lock()
		s.mapper.Replay = false
		s.mapper.Break()
		s.mapMu.Unlock()
		if err != nil {
			s.log.Warn("acp: session/load failed, starting a new session", "err", err)
			setup, err = s.client.NewSession(ictx, plan.Dir, s.spec.ExtraDirs, servers)
		}
	} else {
		setup, err = s.client.NewSession(ictx, plan.Dir, s.spec.ExtraDirs, servers)
	}
	if err != nil {
		return s.startErr("session/new", err)
	}
	s.mu.Lock()
	s.sid = setup.SessionID
	s.applySetupLocked(setup)
	s.firstPrompt = s.spec.Resume == "" || !s.client.Caps.LoadSession
	s.mu.Unlock()
	if s.o.OnAgentRef != nil {
		s.o.OnAgentRef(setup.SessionID)
	}
	s.applyModel(ictx)
	s.emit("setup")
	if s.spec.Prompt != "" || len(s.spec.Images) > 0 {
		return s.Prompt(s.spec.Prompt, s.spec.Images, nil, false)
	}
	return nil
}

func (s *Session) startErr(step string, err error) error {
	var re *RPCError
	if errors.As(err, &re) && re.Code == CodeAuthRequired {
		return fmt.Errorf("agent 尚未登入 (%s): %s", step, re.Message)
	}
	if tail := s.stderr.tail(6); tail != "" && (errors.Is(err, ErrClosed) || errors.Is(err, io.EOF)) {
		return fmt.Errorf("acp %s: %w\n%s", step, err, tail)
	}
	return fmt.Errorf("acp %s: %w", step, err)
}

// mcpServers converts the launch plan's servers to session/new entries. http
// and sse servers are only sent when the agent advertised the capability;
// skipped reports the ones dropped.
func mcpServers(in []core.MCPServer, caps AgentCapabilities, skipped func(name, reason string)) []McpServer {
	out := make([]McpServer, 0, len(in))
	for _, m := range in {
		switch m.Type {
		case "http", "sse":
			if (m.Type == "http" && !caps.MCPCapabilities.HTTP) || (m.Type == "sse" && !caps.MCPCapabilities.SSE) {
				if skipped != nil {
					skipped(m.Name, "agent does not support "+m.Type+" MCP servers over ACP")
				}
				continue
			}
			out = append(out, McpServer{Type: m.Type, Name: m.Name, URL: m.URL, Headers: sortedVars(m.Headers)})
		default:
			out = append(out, McpServer{Name: m.Name, Command: m.Command, Args: m.Args, Env: sortedVars(m.Env)})
		}
	}
	return out
}

func sortedVars(m map[string]string) []EnvVariable {
	v := make([]EnvVariable, 0, len(m))
	for k, x := range m {
		v = append(v, EnvVariable{Name: k, Value: x})
	}
	sort.Slice(v, func(i, j int) bool { return v[i].Name < v[j].Name })
	return v
}

func (s *Session) applySetupLocked(setup SessionSetup) {
	if setup.Modes != nil {
		s.st.Modes, s.st.Mode = setup.Modes.AvailableModes, setup.Modes.CurrentModeID
	}
	if setup.Models != nil {
		s.st.Models, s.st.Model = nil, setup.Models.CurrentModelID
		for _, m := range setup.Models.AvailableModels {
			s.st.Models = append(s.st.Models, ModelChoice{ID: m.ModelID, Name: m.Name, Description: m.Description})
		}
	}
	if setup.ConfigOptions != nil {
		s.applyConfigLocked(setup.ConfigOptions)
	}
}

func (s *Session) applyConfigLocked(opts []ConfigOption) {
	s.st.Config = opts
	for _, o := range opts {
		switch o.Category {
		case "model":
			s.st.Models, s.st.Model = nil, o.Current()
			for _, v := range o.Values() {
				s.st.Models = append(s.st.Models, ModelChoice{ID: v.Value, Name: v.Name, Description: v.Description})
			}
		case "mode":
			if len(s.st.Modes) == 0 {
				for _, v := range o.Values() {
					s.st.Modes = append(s.st.Modes, SessionMode{ID: v.Value, Name: v.Name, Description: v.Description})
				}
			}
			s.st.Mode = o.Current()
		}
	}
}

func (s *Session) applyModel(ctx context.Context) {
	want := s.spec.Model
	if want == "" {
		return
	}
	s.mu.Lock()
	cur := s.st.Model
	s.mu.Unlock()
	if cur == want {
		return
	}
	if err := s.SetModel(ctx, want); err != nil {
		s.log.Warn("acp: cannot select model", "model", want, "err", err)
	}
}

// ---------------------------------------------------------------- state

func (s *Session) setStateLocked(st model.SessionState) (changed bool) {
	if s.state == st {
		return false
	}
	s.state = st
	return true
}

func (s *Session) pushState(st model.SessionState, changed bool) {
	if changed && s.o.OnState != nil {
		s.o.OnState(st)
	}
	if changed {
		s.emit("state")
	}
}

// State returns a snapshot.
func (s *Session) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	st.State, st.Turn, st.Queued, st.AgentRef, st.Ended = s.state, s.turn, len(s.queue), s.sid, s.ended
	st.Queue = nil
	for _, q := range s.queue {
		st.Queue = append(st.Queue, q.text)
	}
	st.Pending = []PermissionView{}
	for _, p := range s.perms {
		st.Pending = append(st.Pending, p.view)
	}
	sortPerms(st.Pending)
	if st.Commands == nil {
		st.Commands = []Command{}
	}
	if st.Modes == nil {
		st.Modes = []SessionMode{}
	}
	if st.Models == nil {
		st.Models = []ModelChoice{}
	}
	return st
}

func sortPerms(p []PermissionView) {
	for i := 1; i < len(p); i++ {
		for j := i; j > 0 && p[j].ID < p[j-1].ID; j-- {
			p[j], p[j-1] = p[j-1], p[j]
		}
	}
}

// emit publishes an "acp" event; UIs refetch acp.state.
func (s *Session) emit(typ string) {
	if s.o.Bus == nil {
		return
	}
	b, _ := json.Marshal(map[string]string{"type": typ})
	s.o.Bus.Publish(model.Event{ID: model.NewID("e"), Kind: model.EvACP, Time: s.o.Now(), Session: s.o.Session, Source: "acp", Data: b})
}

// Done is closed when the host has shut down.
func (s *Session) Done() <-chan struct{} { return s.done }

// AgentRef is the agent's own session id.
func (s *Session) AgentRef() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sid
}

// LastText is the final assistant message of the most recent turn.
func (s *Session) LastText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastText
}

// LastStop is the stop reason of the most recent turn.
func (s *Session) LastStop() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastStop
}

// Stderr returns the last n lines the agent wrote to stderr.
func (s *Session) Stderr(n int) string { return s.stderr.tail(n) }

// ---------------------------------------------------------------- prompts

// Prompt sends a user message. While a turn is running it is queued (the
// draft waits for the turn to end) unless interrupt is set, which cancels the
// running turn and sends this message as soon as the agent stops.
func (s *Session) Prompt(text string, images, files []string, interrupt bool) error {
	if strings.TrimSpace(text) == "" && len(images) == 0 && len(files) == 0 {
		return errors.New("acp: empty prompt")
	}
	q := queued{text: text, images: images, files: files, interrupt: interrupt}
	s.mu.Lock()
	if s.ended || s.closing {
		s.mu.Unlock()
		return errors.New("acp: session has ended")
	}
	if s.sid == "" {
		s.mu.Unlock()
		return errors.New("acp: session not started")
	}
	if s.turn {
		if interrupt {
			s.queue = append([]queued{q}, s.queue...)
			s.mu.Unlock()
			s.cancelTurn()
		} else {
			s.queue = append(s.queue, q)
			s.mu.Unlock()
		}
		s.emit("queue")
		return nil
	}
	s.turn = true
	changed := s.setStateLocked(model.StateWorking)
	s.mu.Unlock()
	s.pushState(model.StateWorking, changed)
	go s.runTurn(q)
	return nil
}

func (s *Session) blocks(q queued, first bool) []ContentBlock {
	text := q.text
	if first && len(s.spec.ExtraDirs) > 0 && !s.client.SupportsAdditionalDirs() {
		text = strings.TrimSpace(text + "\n\n(Other folders of this project you may read and edit: " + strings.Join(s.spec.ExtraDirs, ", ") + ")")
	}
	var bs []ContentBlock
	if text != "" {
		bs = append(bs, ContentBlock{Type: "text", Text: text})
	}
	for _, p := range q.images {
		if s.client.Caps.PromptCapabilities.Image {
			if b, err := os.ReadFile(p); err == nil {
				bs = append(bs, ContentBlock{Type: "image", Data: base64.StdEncoding.EncodeToString(b), MimeType: imageMime(p), URI: fileURI(p)})
				continue
			}
		}
		bs = append(bs, ContentBlock{Type: "text", Text: "(attached image: " + p + ")"})
	}
	for _, p := range q.files {
		bs = append(bs, ContentBlock{Type: "resource_link", URI: fileURI(p), Name: filepath.Base(p)})
	}
	return bs
}

func imageMime(p string) string {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	return "image/png"
}

func fileURI(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(p)}
	if !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	return u.String()
}

func userText(q queued) string {
	t := q.text
	for _, p := range q.images {
		t += "\n📎 " + filepath.Base(p)
	}
	for _, p := range q.files {
		t += "\n📄 " + filepath.ToSlash(p)
	}
	return strings.TrimSpace(t)
}

func (s *Session) append(items ...model.OutputItem) {
	if s.o.Output == nil {
		return
	}
	for _, it := range items {
		s.o.Output.Append(it)
	}
}

func (s *Session) runTurn(q queued) {
	s.mapMu.Lock()
	s.mapper.ResetTurn()
	s.append(s.mapper.User(userText(q)))
	s.mapMu.Unlock()

	s.mu.Lock()
	first := s.firstPrompt
	s.firstPrompt = false
	sid := s.sid
	pctx, pcancel := context.WithCancel(s.ctx)
	s.promptStop = pcancel
	s.cancelling = false
	s.mu.Unlock()

	resp, err := s.client.Prompt(pctx, sid, s.blocks(q, first))
	pcancel()

	s.mapMu.Lock()
	text := s.mapper.LastAssistant()
	s.mapper.Break()
	switch {
	case err != nil && s.ctx.Err() == nil && !errors.Is(err, context.Canceled):
		msg := err.Error()
		if t := s.stderr.tail(4); t != "" && errors.Is(err, ErrClosed) {
			msg += "\n" + t
		}
		s.append(s.mapper.Notice("error", "錯誤:"+msg))
	case err == nil && (resp.StopReason == StopMaxTokens || resp.StopReason == StopRefusal || resp.StopReason == StopMaxTurns):
		s.append(s.mapper.Notice("agent", map[string]string{
			StopMaxTokens: "已達 token 上限,回合提前結束。", StopRefusal: "agent 拒絕了這個請求。", StopMaxTurns: "已達單回合工具呼叫上限。",
		}[resp.StopReason]))
	}
	s.mapMu.Unlock()

	s.mu.Lock()
	s.lastText, s.lastStop = text, resp.StopReason
	if err != nil {
		s.lastStop = "error"
	}
	s.turn, s.cancelling, s.promptStop = false, false, nil
	var next *queued
	if len(s.queue) > 0 && !s.closing && s.conn.Err() == nil && !isClosed(s.conn) {
		n := s.queue[0]
		s.queue = s.queue[1:]
		next = &n
		s.turn = true
	}
	st := model.StateIdle
	if next != nil {
		st = model.StateWorking
	}
	if s.ended {
		st = s.state
	}
	changed := s.setStateLocked(st)
	s.mu.Unlock()
	if next != nil {
		s.emit("queue")
		s.pushState(st, changed)
		go s.runTurn(*next)
		return
	}
	s.pushState(st, changed)
	if s.o.OnTurnEnd != nil {
		stop := resp.StopReason
		if err != nil {
			stop = "error"
		}
		s.o.OnTurnEnd(stop, err)
	}
}

func isClosed(c *Conn) bool {
	select {
	case <-c.Done():
		return true
	default:
		return false
	}
}

// Cancel stops the running turn (Esc). Drafts waiting in the queue are
// dropped; a pending interrupting prompt is kept.
func (s *Session) Cancel() error {
	s.mu.Lock()
	var keep []queued
	for _, q := range s.queue {
		if q.interrupt {
			keep = append(keep, q)
		}
	}
	dropped := len(keep) != len(s.queue)
	s.queue = keep
	running := s.turn
	s.mu.Unlock()
	if dropped {
		s.emit("queue")
	}
	if running {
		s.cancelTurn()
	}
	return nil
}

func (s *Session) cancelTurn() {
	s.mu.Lock()
	if !s.turn || s.cancelling {
		s.mu.Unlock()
		return
	}
	s.cancelling = true
	stop := s.promptStop
	sid := s.sid
	perms := make([]*pendingPerm, 0, len(s.perms))
	for _, p := range s.perms {
		perms = append(perms, p)
	}
	s.mu.Unlock()
	for _, p := range perms { // a cancelled turn must answer its pending permission requests
		select {
		case p.ch <- "":
		default:
		}
	}
	_ = s.client.Cancel(sid)
	if stop != nil {
		time.AfterFunc(cancelGrace, stop)
	}
}

// ---------------------------------------------------------------- mode / model

// SetMode switches the session mode.
func (s *Session) SetMode(ctx context.Context, mode string) error {
	s.mu.Lock()
	sid := s.sid
	s.mu.Unlock()
	if err := s.client.SetMode(ctx, sid, mode); err != nil {
		return err
	}
	s.mu.Lock()
	s.st.Mode = mode
	s.mu.Unlock()
	s.emit("mode")
	return nil
}

// SetModel selects a model: through the "model" config option when the agent
// offers one, else the unstable session/set_model.
func (s *Session) SetModel(ctx context.Context, id string) error {
	s.mu.Lock()
	sid := s.sid
	var optID string
	for _, o := range s.st.Config {
		if o.Category == "model" {
			optID = o.ID
		}
	}
	s.mu.Unlock()
	if optID != "" {
		opts, err := s.client.SetConfig(ctx, sid, optID, id)
		if err != nil {
			return err
		}
		s.mu.Lock()
		if opts != nil {
			s.applyConfigLocked(opts)
		}
		s.st.Model = id
		s.mu.Unlock()
		s.emit("config")
		return nil
	}
	if err := s.client.SetModel(ctx, sid, id); err != nil {
		return err
	}
	s.mu.Lock()
	s.st.Model = id
	s.mu.Unlock()
	s.emit("config")
	return nil
}

// SetConfig sets any config option.
func (s *Session) SetConfig(ctx context.Context, option string, value any) error {
	s.mu.Lock()
	sid := s.sid
	s.mu.Unlock()
	opts, err := s.client.SetConfig(ctx, sid, option, value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if opts != nil {
		s.applyConfigLocked(opts)
	}
	s.mu.Unlock()
	s.emit("config")
	return nil
}

// ---------------------------------------------------------------- agent -> client

// HandleNotification implements Handler.
func (s *Session) HandleNotification(method string, params json.RawMessage) {
	if method != MSessionUpdate {
		return
	}
	s.mapMu.Lock()
	res := s.mapper.Apply(params)
	s.append(res.Items...)
	s.mapMu.Unlock()
	s.applyResult(res)
}

func (s *Session) applyResult(res Result) {
	if res.Commands != nil || res.Mode != nil || res.Config != nil || res.Title != nil || res.Usage != nil {
		s.mu.Lock()
		if res.Commands != nil {
			s.st.Commands = *res.Commands
		}
		if res.Mode != nil {
			s.st.Mode = *res.Mode
		}
		if res.Config != nil {
			s.applyConfigLocked(*res.Config)
		}
		if res.Title != nil {
			s.st.Title = *res.Title
		}
		if res.Usage != nil {
			u := *res.Usage
			s.st.Usage = &u
		}
		s.mu.Unlock()
	}
	switch {
	case res.Commands != nil:
		s.emit("commands")
	case res.Mode != nil:
		s.emit("mode")
	case res.Config != nil:
		s.emit("config")
	case res.Title != nil:
		s.emit("title")
	}
	if res.Usage != nil && s.o.Bus != nil {
		b, _ := json.Marshal(res.Usage)
		s.o.Bus.Publish(model.Event{ID: model.NewID("e"), Kind: model.EvACPUsage, Time: s.o.Now(), Session: s.o.Session, Source: "acp", Data: b})
	}
}

// HandleRequest implements Handler.
func (s *Session) HandleRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case MRequestPermission:
		return s.permission(ctx, params)
	case MFSRead:
		var r ReadTextFileRequest
		if err := json.Unmarshal(params, &r); err != nil {
			return nil, &RPCError{Code: CodeInvalidParams, Message: err.Error()}
		}
		c, err := s.fs.Read(r)
		if err != nil {
			return nil, err
		}
		return map[string]string{"content": c}, nil
	case MFSWrite:
		var r WriteTextFileRequest
		if err := json.Unmarshal(params, &r); err != nil {
			return nil, &RPCError{Code: CodeInvalidParams, Message: err.Error()}
		}
		if err := s.fs.Write(r); err != nil {
			return nil, err
		}
		return struct{}{}, nil
	case MTermCreate:
		var r CreateTerminalRequest
		if err := json.Unmarshal(params, &r); err != nil {
			return nil, &RPCError{Code: CodeInvalidParams, Message: err.Error()}
		}
		id, err := s.terms.Create(r)
		if err != nil {
			return nil, err
		}
		return map[string]string{"terminalId": id}, nil
	case MTermOutput, MTermWait, MTermKill, MTermRelease:
		var r TerminalRef
		if err := json.Unmarshal(params, &r); err != nil {
			return nil, &RPCError{Code: CodeInvalidParams, Message: err.Error()}
		}
		switch method {
		case MTermOutput:
			return s.terms.Output(r.TerminalID)
		case MTermWait:
			st, err := s.terms.Wait(r.TerminalID, ctx.Done())
			if err != nil {
				return nil, err
			}
			return st, nil
		case MTermKill:
			return struct{}{}, s.terms.Kill(r.TerminalID)
		default:
			return struct{}{}, s.terms.Release(r.TerminalID)
		}
	}
	return nil, &RPCError{Code: CodeMethodNotFound, Message: "method not found: " + method}
}

func (s *Session) terminalExited(id string) {
	s.mapMu.Lock()
	items := s.mapper.Touch(id)
	s.append(items...)
	s.mapMu.Unlock()
}

// ---------------------------------------------------------------- permissions

func (s *Session) permission(ctx context.Context, params json.RawMessage) (any, error) {
	var req RequestPermissionRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, &RPCError{Code: CodeInvalidParams, Message: err.Error()}
	}
	respond := func(optionID string) (any, error) {
		var r RequestPermissionResponse
		if optionID == "" {
			r.Outcome.Outcome = "cancelled"
		} else {
			r.Outcome.Outcome, r.Outcome.OptionID = "selected", optionID
		}
		return r, nil
	}
	if s.o.AutoApprove {
		for _, k := range []string{"allow_once", "allow_always"} {
			for _, o := range req.Options {
				if o.Kind == k {
					return respond(o.OptionID)
				}
			}
		}
		return respond("")
	}
	title, kind, detail, tdata := describePermission(req.ToolCall)
	id := string(model.NewID("p"))
	pp := &pendingPerm{
		view: PermissionView{ID: id, Title: title, Kind: kind, Detail: detail, Options: req.Options},
		ch:   make(chan string, 1),
	}
	itemData := func(status, chosen string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{
			"permission": true, "requestId": id, "title": title, "kind": kind, "detail": detail,
			"tool": tdata, "options": req.Options, "status": status, "chosen": chosen,
		})
		return b
	}
	s.mapMu.Lock()
	pp.item = s.mapper.Notice("permission", title)
	pp.item.Data = itemData("pending", "")
	s.append(pp.item)
	s.mapMu.Unlock()

	s.mu.Lock()
	s.perms[id] = pp
	changed := s.setStateLocked(model.StateBlocked)
	s.mu.Unlock()
	s.pushState(model.StateBlocked, changed)
	s.emit("permission")
	if s.o.OnPermission != nil {
		s.o.OnPermission(pp.view, false, "")
	}
	if s.o.Bus != nil {
		b, _ := json.Marshal(model.Approval{ID: model.ID(id), Session: s.o.Session, Summary: title, Detail: detail})
		s.o.Bus.Publish(model.Event{ID: model.NewID("e"), Kind: model.EvApproval, Time: s.o.Now(), Session: s.o.Session, Source: "acp", Data: b})
	}

	var chosen string
	select {
	case chosen = <-pp.ch:
	case <-ctx.Done():
	case <-s.ctx.Done():
	}
	status := "selected"
	if chosen == "" {
		status = "cancelled"
	}
	s.mapMu.Lock()
	pp.item.Data = itemData(status, chosen)
	s.append(pp.item)
	s.mapMu.Unlock()

	s.mu.Lock()
	delete(s.perms, id)
	st := s.state
	var changed2 bool
	if len(s.perms) == 0 && s.state == model.StateBlocked {
		st = model.StateWorking
		if !s.turn {
			st = model.StateIdle
		}
		changed2 = s.setStateLocked(st)
	}
	s.mu.Unlock()
	s.pushState(st, changed2)
	s.emit("permission")
	if s.o.OnPermission != nil {
		s.o.OnPermission(pp.view, true, chosen)
	}
	return respond(chosen)
}

// Respond answers a pending permission request. An empty optionID declines
// by cancelling it.
func (s *Session) Respond(permissionID, optionID string) error {
	s.mu.Lock()
	p := s.perms[permissionID]
	s.mu.Unlock()
	if p == nil {
		return errors.New("acp: no such pending permission request")
	}
	if optionID != "" {
		ok := false
		for _, o := range p.view.Options {
			if o.OptionID == optionID {
				ok = true
			}
		}
		if !ok {
			return errors.New("acp: unknown permission option " + optionID)
		}
	}
	select {
	case p.ch <- optionID:
	default:
		return errors.New("acp: permission request already answered")
	}
	return nil
}

func describePermission(raw json.RawMessage) (title, kind, detail string, data map[string]any) {
	var t struct {
		Title     string           `json:"title"`
		Kind      string           `json:"kind"`
		Content   []rawToolContent `json:"content"`
		Locations []Location       `json:"locations"`
		RawInput  json.RawMessage  `json:"rawInput"`
	}
	_ = json.Unmarshal(raw, &t)
	title, kind = t.Title, t.Kind
	if title == "" {
		title = "工具呼叫"
	}
	var diffs []DiffInfo
	var parts []string
	for _, c := range t.Content {
		switch c.Type {
		case "diff":
			diffs = append(diffs, diffInfo(c.Path, c.OldText, c.NewText))
		case "content":
			if s := blockText(c.Content); s != "" {
				parts = append(parts, s)
			}
		}
	}
	for _, d := range diffs {
		parts = append(parts, fmt.Sprintf("%s · +%d −%d", d.Path, d.Added, d.Removed))
	}
	if len(parts) == 0 && len(t.RawInput) > 0 && string(t.RawInput) != "null" {
		parts = append(parts, trunc(string(t.RawInput), 600))
	}
	detail = trunc(strings.Join(parts, "\n"), 1200)
	data = map[string]any{"kind": kind, "title": title, "locations": t.Locations, "diffs": diffs}
	return
}

// ---------------------------------------------------------------- shutdown

func (s *Session) connDone() <-chan struct{} {
	if s.conn == nil {
		c := make(chan struct{})
		close(c)
		return c
	}
	return s.conn.Done()
}

func (s *Session) procExited(err error) {
	s.mu.Lock()
	closing := s.closing
	already := s.ended
	s.ended = true
	s.mu.Unlock()
	if closing || already {
		return
	}
	code := 0
	if err != nil {
		code = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	s.finish(code)
}

// finish records an unexpected end of the agent.
func (s *Session) finish(code int) {
	s.mapMu.Lock()
	if code != 0 {
		msg := fmt.Sprintf("agent 已結束(代碼 %d)", code)
		if t := s.stderr.tail(6); t != "" {
			msg += "\n```\n" + t + "\n```"
		}
		s.append(s.mapper.Notice("error", msg))
	} else {
		s.append(s.mapper.Notice("agent", "agent 已結束。"))
	}
	s.mapMu.Unlock()
	s.cancel() // unblock pending permission waits
	st := model.StateDone
	if code != 0 {
		st = model.StateError
	}
	s.mu.Lock()
	s.turn = false
	changed := s.setStateLocked(st)
	s.mu.Unlock()
	s.pushState(st, changed)
	s.terms.Close()
	if s.o.OnExit != nil {
		s.o.OnExit(code)
	}
	s.closeDone()
}

func (s *Session) closeDone() {
	s.doneOnce.Do(func() {
		close(s.done)
		if s.cleanup != nil {
			s.cleanup()
		}
	})
}

// Close ends the session: cancels the turn, kills terminals, closes the
// agent's stdin and stops the process. Safe to call more than once.
func (s *Session) Close() {
	s.cancel() // aborts a Start in flight
	s.starting.Lock()
	s.starting.Unlock() //nolint:staticcheck // barrier: wait for Start to return
	s.shutdown()
}

func (s *Session) shutdown() {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		<-s.done
		return
	}
	s.closing = true
	s.queue = nil
	turn := s.turn
	sid := s.sid
	s.mu.Unlock()
	if turn && s.client != nil && sid != "" {
		_ = s.client.Cancel(sid)
	}
	s.cancel()
	if s.terms != nil {
		s.terms.Close()
	}
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	if s.proc != nil && s.proc.Process != nil {
		select {
		case <-s.connDone():
		case <-time.After(1500 * time.Millisecond):
		}
		killTree(s.proc.Process)
	}
	if s.conn != nil {
		s.conn.Close()
	}
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
	s.closeDone()
}
