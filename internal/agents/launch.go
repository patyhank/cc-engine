package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

// maxArgPrompt is the longest prompt passed on the command line. Windows caps a
// whole command line at 32k chars, so longer prompts go through a file or stdin.
const maxArgPrompt = 12000

type taskKey struct{}

type taskInfo struct {
	task  model.ID
	depth int
}

// WithTask records the task (and delegation depth) a launch belongs to; Launch
// exports them as CCE_TASK_ID / CCE_DEPTH. LaunchRequest has no such fields.
func WithTask(ctx context.Context, task model.ID, depth int) context.Context {
	return context.WithValue(ctx, taskKey{}, taskInfo{task, depth})
}

// built is a fully prepared invocation.
type built struct {
	core.LaunchPlan
	Stdin       string // prompt fed on stdin (headless, long prompts)
	LastMsgFile string // file the CLI writes its final message to (codex -o)
}

// buildIn is the input shared by the per-agent builders.
type buildIn struct {
	core.LaunchRequest
	Bin    string
	RunDir string
	Task   model.ID
	Depth  int

	// Complete mode (extapi.CompleteRequest), always headless.
	Complete bool
	ReadOnly bool
	System   string
	JSON     bool

	s       *Service
	out     built
	files   []string
	links   []string
	rmDirs  []string
	tmpDirs []string
}

func (b *buildIn) headless() bool { return b.Complete || !b.Interactive }

func (b *buildIn) hasRelay() bool { return !b.Complete && b.RelayExe != "" }

// write creates a file under RunDir (removed by Cleanup).
func (b *buildIn) write(name string, data []byte) (string, error) {
	p := filepath.Join(b.RunDir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return "", err
	}
	b.files = append(b.files, p)
	return p, nil
}

func (b *buildIn) writeJSON(name string, v any) (string, error) {
	data, err := marshalJSON(v)
	if err != nil {
		return "", err
	}
	return b.write(name, data)
}

func (b *buildIn) env(kv ...string) { b.out.Env = append(b.out.Env, kv...) }

func (b *buildIn) cleanup() {
	for _, l := range b.links {
		_ = os.Remove(l) // a link, never its target
	}
	for _, f := range b.files {
		_ = os.Remove(f)
	}
	for _, d := range b.rmDirs {
		_ = os.RemoveAll(d)
	}
	for _, d := range b.tmpDirs {
		_ = os.RemoveAll(d)
	}
	_ = os.Remove(b.RunDir) // only if now empty
}

// marshalJSON is json.MarshalIndent without HTML escaping.
func marshalJSON(v any) ([]byte, error) {
	var sb strings.Builder
	enc := json.NewEncoder(&sb)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return []byte(sb.String()), nil
}

// compactJSON is a one-line marshalJSON.
func compactJSON(v any) string {
	var sb strings.Builder
	enc := json.NewEncoder(&sb)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSpace(sb.String())
}

// mention is an @path file mention, quoted when the path has spaces.
func mention(p string) string {
	if strings.ContainsAny(p, " \t") {
		return `@"` + p + `"`
	}
	return "@" + p
}

// promptWithImages appends @path mentions for images.
func (b *buildIn) promptWithImages(p string) string {
	if len(b.Images) == 0 {
		return p
	}
	ms := make([]string, len(b.Images))
	for i, im := range b.Images {
		ms[i] = mention(im)
	}
	return strings.TrimSpace(p + "\n\n" + strings.Join(ms, "\n"))
}

// fullPrompt is the prompt text with the Complete-mode system text and JSON
// instruction folded in, for CLIs without a system-prompt flag.
func (b *buildIn) fullPrompt(inlineSystem bool) string {
	p := b.Prompt
	if b.Complete {
		if inlineSystem && strings.TrimSpace(b.System) != "" {
			p = "<system>\n" + strings.TrimSpace(b.System) + "\n</system>\n\n" + p
		}
		if b.JSON {
			p += "\n\nRespond with a single valid JSON value and nothing else: no prose, no code fences."
		}
	}
	return p
}

// withDirsHint tells CLIs without an --add-dir equivalent about the project's other folders.
func (b *buildIn) withDirsHint(p string) string {
	if len(b.ExtraDirs) == 0 {
		return p
	}
	return strings.TrimSpace(p + "\n\n(Other folders of this project you may read and edit: " + strings.Join(b.ExtraDirs, ", ") + ")")
}

// argPrompt keeps a prompt short enough for the command line: a long one is
// written to RunDir and replaced by a pointer to it. The bool reports that the
// file was used (the CLI then needs read access to RunDir).
func (b *buildIn) argPrompt(p string) (string, bool, error) {
	if len(p) <= maxArgPrompt {
		return p, false, nil
	}
	f, err := b.write("prompt.md", []byte(p))
	if err != nil {
		return "", false, err
	}
	return "Your full instructions are in the file " + f + ". Read it completely first, then carry them out.", true, nil
}

func fileURL(p string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(p)}
	if !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	return u.String()
}

// ---------------------------------------------------------------- Launch

// Launch builds the argv/env for starting an agent, interactive or headless.
func (s *Service) Launch(ctx context.Context, req core.LaunchRequest) (core.LaunchPlan, error) {
	bin, err := s.binPath(req.Agent)
	if err != nil {
		return core.LaunchPlan{}, err
	}
	if req.Session == "" {
		req.Session = model.NewID("s")
	}
	ti, _ := ctx.Value(taskKey{}).(taskInfo)
	b := &buildIn{LaunchRequest: req, Bin: bin, RunDir: paths.RunDir(string(req.Session)), Task: ti.task, Depth: ti.depth, s: s}
	b.out.Dir = req.Dir
	b.env("CCE_SESSION=" + string(req.Session))
	if ti.task != "" {
		b.env("CCE_TASK_ID=" + string(ti.task))
	}
	if ti.task != "" || ti.depth > 0 {
		b.env("CCE_DEPTH=" + strconv.Itoa(ti.depth))
	}
	if err := s.build(b); err != nil {
		b.cleanup()
		return core.LaunchPlan{}, err
	}
	plan := b.out.LaunchPlan
	plan.Cleanup = b.cleanup
	return plan, nil
}

func (s *Service) build(b *buildIn) error {
	switch b.Agent {
	case model.AgentClaude:
		return buildClaude(b)
	case model.AgentCodex:
		return buildCodex(b)
	case model.AgentOpenCode:
		return buildOpenCode(b)
	case model.AgentGrok:
		return s.buildGrok(b)
	case model.AgentAgy:
		return buildAgy(b)
	}
	return fmt.Errorf("agents: unknown agent %q", b.Agent)
}

// ---------------------------------------------------------------- hooks / mcp json

// HookEvents are the normalized hook names cc-engine listens to.
var HookEvents = []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Notification", "Stop", "SessionEnd"}

// HookCommand is the command line an agent runs for one hook event. The path
// uses forward slashes so it survives the bash that Claude Code runs hooks in.
func HookCommand(relayExe, agent, event string) string {
	return `"` + filepath.ToSlash(relayExe) + `" hook ` + agent + " " + event
}

// HookSettings is a Claude-format settings object (also understood by grok's
// hook files) whose hooks call "<relay> hook <agent> <Event>". Bridge may reuse it.
func HookSettings(relayExe, agent string) map[string]any {
	hooks := map[string]any{}
	for _, ev := range HookEvents {
		hooks[ev] = []any{map[string]any{
			"hooks": []any{map[string]any{"type": "command", "command": HookCommand(relayExe, agent, ev)}},
		}}
	}
	return map[string]any{"hooks": hooks}
}

// mcpArgs is the stdio MCP relay command line after the executable.
func mcpArgs(session model.ID) []string { return []string{"mcp", "--session", string(session)} }
