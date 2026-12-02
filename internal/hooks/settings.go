package hooks

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// hookTimeoutSeconds keeps a hook from ever stalling an agent for long; the
// relay itself gives up after ~2s.
const hookTimeoutSeconds = 5

// Command returns the shell command an agent runs for one event:
//
//	"<exe>" hook <agent> <Event> --session <id>
//
// The exe path uses forward slashes so it survives both Git Bash and cmd.
func Command(exe, agent, event, session string) string {
	return fmt.Sprintf("%q hook %s %s --session %s", filepath.ToSlash(exe), agent, event, session)
}

func check(exe, session string) error {
	if exe == "" {
		return errors.New("hooks: exe path required")
	}
	if session == "" || strings.ContainsAny(session, " \t\"'") {
		return errors.New("hooks: invalid session id")
	}
	return nil
}

// groups builds the claude-style {"Event":[{"hooks":[{"type":"command",...}]}]} map.
func groups(exe, agent, session string) map[string]any {
	out := map[string]any{}
	for _, ev := range Events {
		g := map[string]any{
			"hooks": []any{map[string]any{
				"type":    "command",
				"command": Command(exe, agent, ev, session),
				"timeout": hookTimeoutSeconds,
			}},
		}
		switch ev {
		case PreToolUse, PostToolUse:
			g["matcher"] = "*"
		}
		out[ev] = []any{g}
	}
	return out
}

// BuildClaudeSettings returns the JSON for `claude --settings <file-or-json>`:
// hooks for SessionStart, UserPromptSubmit, PreToolUse, PostToolUse,
// Notification, Stop and SessionEnd, each calling the cc-engine relay.
func BuildClaudeSettings(exe, session string) ([]byte, error) {
	if err := check(exe, session); err != nil {
		return nil, err
	}
	return json.MarshalIndent(map[string]any{
		"hooks":      groups(exe, "claude", session),
		"statusLine": map[string]any{"type": "command", "command": StatusLineCommand(exe, "claude", session)},
	}, "", "  ")
}

// StatusLineCommand returns the statusLine command that feeds the usage
// meters: "<exe>" statusline <agent> --session <id>. The relay prints a short
// status text and forwards the JSON to the GUI (or ~/.cce/usage.jsonl).
func StatusLineCommand(exe, agent, session string) string {
	return fmt.Sprintf("%q statusline %s --session %s", filepath.ToSlash(exe), agent, session)
}

// BuildAgySettings returns the JSON for `agy --settings` (session-only
// settings.json keys; the hooks block uses the same shape as Claude's).
func BuildAgySettings(exe, session string) ([]byte, error) {
	if err := check(exe, session); err != nil {
		return nil, err
	}
	return json.MarshalIndent(map[string]any{"hooks": groups(exe, "agy", session)}, "", "  ")
}

// BuildGrokHooks returns the content of a grok hook file ({"hooks": {...}},
// Claude-compatible). Grok has no flag for it: the caller must place it in a
// location Grok reads without touching the user's config (for example a
// per-session GROK_HOME overlay or a plugin dir under paths.RunDir) and
// verify with `grok inspect`.
func BuildGrokHooks(exe, session string) ([]byte, error) {
	if err := check(exe, session); err != nil {
		return nil, err
	}
	return json.MarshalIndent(map[string]any{"hooks": groups(exe, "grok", session)}, "", "  ")
}

// BuildCodexArgs returns `-c hooks.<Event>=[...]` overrides for the codex
// command line (TOML inline values, nothing written to ~/.codex). Codex asks
// for hook trust per source; since the command is cc-engine's own relay we
// also pass --dangerously-bypass-hook-trust for this invocation only.
func BuildCodexArgs(exe, session string) ([]string, error) {
	if err := check(exe, session); err != nil {
		return nil, err
	}
	var args []string
	for _, ev := range Events {
		cmd, _ := json.Marshal(Command(exe, "codex", ev, session)) // JSON string == valid TOML basic string here
		matcher := ""
		if ev == PreToolUse || ev == PostToolUse {
			matcher = `matcher="*",`
		}
		args = append(args, "-c", fmt.Sprintf(`hooks.%s=[{%shooks=[{type="command",command=%s,timeout=%d}]}]`, ev, matcher, cmd, hookTimeoutSeconds))
	}
	return append(args, "--dangerously-bypass-hook-trust"), nil
}

// BuildOpenCodePlugin returns the source of a tiny opencode plugin that
// forwards session/tool events to the relay. OpenCode has no hook config;
// the caller loads this file through a per-session OPENCODE_CONFIG_CONTENT
// {"plugin":[...]} or a temp config dir. Best effort, event names follow
// opencode's plugin API (session.idle, tool.execute.before, ...).
func BuildOpenCodePlugin(exe, session string) (string, error) {
	if err := check(exe, session); err != nil {
		return "", err
	}
	exeJS, _ := json.Marshal(filepath.ToSlash(exe))
	sessJS, _ := json.Marshal(session)
	return `import { spawn } from "node:child_process"
const EXE = ` + string(exeJS) + `
const SESSION = ` + string(sessJS) + `
function relay(event, payload) {
  try {
    const p = spawn(EXE, ["hook", "opencode", event, "--session", SESSION], { stdio: ["pipe", "ignore", "ignore"], windowsHide: true })
    p.on("error", () => {})
    p.stdin.on("error", () => {})
    p.stdin.end(JSON.stringify(payload))
  } catch {}
}
export const CCEngine = async ({ directory }) => ({
  event: async ({ event }) => relay(event.type, { ...event, cwd: directory }),
  "tool.execute.before": async (input, output) => relay("tool.execute.before", { tool: input.tool, sessionID: input.sessionID, args: output.args, cwd: directory }),
  "tool.execute.after": async (input) => relay("tool.execute.after", { tool: input.tool, sessionID: input.sessionID, cwd: directory }),
})
`, nil
}
