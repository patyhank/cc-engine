// Package agents detects agent CLIs (claude, codex, opencode, grok, agy), reports
// login state without reading credentials, lists models, builds zero-footprint
// launch plans (interactive and headless) and runs headless completions.
//
// OWNER: agent "agents". Implements core.Agents. See docs/PLAN.md §0.2, §4.3, §7.
//
// Zero footprint: nothing in an agent's own config directory is ever written.
// Login state comes only from the CLI's own status command (never from
// credential files). Per-session integration (MCP, hooks) lives in files under
// paths.RunDir(session) and is injected through flags or environment.
package agents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ErrNotInstalled is returned when an agent's CLI cannot be found on PATH.
var ErrNotInstalled = errors.New("agents: CLI not installed")

// Login states reported in extapi.AgentInfo.LoggedIn.
const (
	LoginYes      = "yes"
	LoginNo       = "no"
	LoginExpiring = "expiring"
	LoginUnknown  = "unknown"
)

// Cmd is one CLI invocation made through a Runner.
type Cmd struct {
	Name  string
	Args  []string
	Dir   string
	Env   []string // extra KEY=VALUE on top of the process environment
	Stdin string
}

// Result is the outcome of a Cmd. A non-zero exit is reported through
// ExitCode, not as an error; err is only for failures to start or ctx expiry.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Runner executes a CLI. Tests inject a fake.
type Runner func(ctx context.Context, c Cmd) (Result, error)

// Options configures a Service. Zero values pick production defaults.
type Options struct {
	LookPath func(file string) (string, error) // default exec.LookPath
	Run      Runner                            // default: os/exec
	Now      func() time.Time                  // default time.Now
	Log      *slog.Logger                      // default slog.Default()

	DetectTTL time.Duration // install/version cache, default 5m
	LoginTTL  time.Duration // login-state cache, default 60s
	ModelsTTL time.Duration // model-list cache, default 10m
	ProbeTime time.Duration // timeout of each status/models/version probe, default 20s

	// GrokHome overrides the source of grok's home (default $GROK_HOME or ~/.grok).
	// It is only read (entries linked into a per-session overlay), never written.
	GrokHome string
}

// Service implements core.Agents (and so extapi.AgentsAPI).
type Service struct {
	o      Options
	detect ttlCache[detectInfo]
	login  ttlCache[string]
	models ttlCache[[]string]
}

var (
	_ core.Agents      = (*Service)(nil)
	_ extapi.AgentsAPI = (*Service)(nil)
)

// New returns a Service.
func New(o Options) *Service {
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	if o.Run == nil {
		o.Run = execRunner
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.DetectTTL == 0 {
		o.DetectTTL = 5 * time.Minute
	}
	if o.LoginTTL == 0 {
		o.LoginTTL = 60 * time.Second
	}
	if o.ModelsTTL == 0 {
		o.ModelsTTL = 10 * time.Minute
	}
	if o.ProbeTime == 0 {
		o.ProbeTime = 20 * time.Second
	}
	return &Service{o: o}
}

// Invalidate drops cached detection/login/model data (call after a login tab closes).
func (s *Service) Invalidate() {
	s.detect.clear()
	s.login.clear()
	s.models.clear()
}

// ---------------------------------------------------------------- specs

// agentSpec is the static knowledge about one agent CLI.
type agentSpec struct {
	id        model.AgentID
	name      string   // display name
	bin       string   // executable name
	loginArgs []string // args (after the binary) that log in, run in a tab
	curated   []string // fallback model list
}

var specs = map[model.AgentID]agentSpec{
	model.AgentClaude: {
		id: model.AgentClaude, name: "Claude Code", bin: "claude",
		loginArgs: []string{"auth", "login"},
		curated:   []string{"opus", "sonnet", "haiku"},
	},
	model.AgentCodex: {
		id: model.AgentCodex, name: "Codex", bin: "codex",
		loginArgs: []string{"login"},
		curated:   []string{"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna"},
	},
	model.AgentOpenCode: {
		id: model.AgentOpenCode, name: "OpenCode", bin: "opencode",
		loginArgs: []string{"auth", "login"},
		curated:   []string{"openai/gpt-5.6-sol", "anthropic/claude-sonnet-4-5"},
	},
	model.AgentGrok: {
		id: model.AgentGrok, name: "Grok Build", bin: "grok",
		loginArgs: []string{"login"},
		curated:   []string{"grok-4.6", "grok-4.7", "grok-4.5"},
	},
	model.AgentAgy: {
		id: model.AgentAgy, name: "Antigravity", bin: "agy",
		loginArgs: nil, // agy has no login subcommand; it signs in on first start
		curated:   []string{"gemini-4-neon-high", "gemini-4-carbon-high"},
	},
}

func specFor(id model.AgentID) (agentSpec, error) {
	sp, ok := specs[id]
	if !ok {
		return agentSpec{}, fmt.Errorf("agents: unknown agent %q", id)
	}
	return sp, nil
}

// ---------------------------------------------------------------- cache

type cacheEntry[T any] struct {
	v   T
	exp time.Time
}

type ttlCache[T any] struct {
	mu sync.Mutex
	m  map[model.AgentID]cacheEntry[T]
}

func (c *ttlCache[T]) get(id model.AgentID, now time.Time) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[id]
	if !ok || !now.Before(e.exp) {
		var zero T
		return zero, false
	}
	return e.v, true
}

func (c *ttlCache[T]) put(id model.AgentID, v T, exp time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[model.AgentID]cacheEntry[T]{}
	}
	c.m[id] = cacheEntry[T]{v: v, exp: exp}
}

func (c *ttlCache[T]) clear() {
	c.mu.Lock()
	c.m = nil
	c.mu.Unlock()
}

// ---------------------------------------------------------------- API

// List reports every built-in agent: installed, version, login state, models.
// Probes run concurrently; each failure degrades to "unknown"/curated data.
func (s *Service) List(ctx context.Context) ([]extapi.AgentInfo, error) {
	out := make([]extapi.AgentInfo, len(model.AllAgents))
	var wg sync.WaitGroup
	for i, id := range model.AllAgents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = s.info(ctx, id)
		}()
	}
	wg.Wait()
	return out, ctx.Err()
}

func (s *Service) info(ctx context.Context, id model.AgentID) extapi.AgentInfo {
	sp := specs[id]
	d := s.detectAgent(ctx, id)
	info := extapi.AgentInfo{ID: id, Name: sp.name, Installed: d.Path != "", Version: d.Version, LoggedIn: LoginUnknown}
	if !info.Installed {
		info.LoggedIn = LoginNo
		return info
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); info.LoggedIn = s.loginState(ctx, id) }()
	go func() { defer wg.Done(); info.Models, _ = s.Models(ctx, id) }()
	wg.Wait()
	return info
}

// Models lists the models an agent offers: from its CLI when it has a list
// command, otherwise (or on failure) a curated default list. Cached.
func (s *Service) Models(ctx context.Context, id model.AgentID) ([]string, error) {
	sp, err := specFor(id)
	if err != nil {
		return nil, err
	}
	if v, ok := s.models.get(id, s.o.Now()); ok {
		return append([]string(nil), v...), nil
	}
	list := s.fetchModels(ctx, sp)
	if len(list) == 0 {
		list = append([]string(nil), sp.curated...)
	}
	s.models.put(id, list, s.o.Now().Add(s.o.ModelsTTL))
	return append([]string(nil), list...), nil
}

// LoginArgv is the command to run in a tab to log in (argv[0] resolved when installed).
func (s *Service) LoginArgv(id model.AgentID) []string {
	sp, err := specFor(id)
	if err != nil {
		return nil
	}
	bin := sp.bin
	if p, err := s.o.LookPath(sp.bin); err == nil {
		bin = p
	}
	return append([]string{bin}, sp.loginArgs...)
}

// binPath resolves the agent's executable.
func (s *Service) binPath(id model.AgentID) (string, error) {
	sp, err := specFor(id)
	if err != nil {
		return "", err
	}
	p, err := s.o.LookPath(sp.bin)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrNotInstalled, sp.bin)
	}
	return p, nil
}

// probe runs a status/list command with the probe timeout.
func (s *Service) probe(ctx context.Context, id model.AgentID, args ...string) (Result, error) {
	bin, err := s.binPath(id)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.o.ProbeTime)
	defer cancel()
	return s.o.Run(ctx, Cmd{Name: bin, Args: args})
}

// splitRef parses "agent:model" ("claude:" means the default model).
func splitRef(ref model.ModelRef) (model.AgentID, string, error) {
	a, m, _ := strings.Cut(string(ref), ":")
	id := model.AgentID(strings.TrimSpace(a))
	if _, ok := specs[id]; !ok {
		return "", "", fmt.Errorf("agents: unknown agent in model ref %q", ref)
	}
	return id, strings.TrimSpace(m), nil
}
