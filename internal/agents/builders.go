package agents

import (
	"path/filepath"
	"strings"
)

// ---------------------------------------------------------------- claude

// buildClaude: --mcp-config/--settings point at files under RunDir, so nothing
// in ~/.claude is touched. The prompt follows "--" because --add-dir and
// --mcp-config are variadic and would swallow a bare positional.
func buildClaude(b *buildIn) error {
	a := []string{b.Bin}
	if b.headless() {
		a = append(a, "-p", "--output-format", "stream-json", "--verbose")
	}
	if b.Model != "" {
		a = append(a, "--model", b.Model)
	}
	if b.Complete {
		a = append(a, "--strict-mcp-config", "--no-session-persistence")
		if b.ReadOnly {
			a = append(a, "--permission-mode", "plan")
		}
		if strings.TrimSpace(b.System) != "" {
			a = append(a, "--append-system-prompt", strings.TrimSpace(b.System))
		}
	}
	if b.hasRelay() {
		mcp, err := b.writeJSON("mcp.json", map[string]any{"mcpServers": map[string]any{
			"cc-engine": map[string]any{"type": "stdio", "command": b.RelayExe, "args": mcpArgs(b.Session)},
		}})
		if err != nil {
			return err
		}
		settings, err := b.writeJSON("settings.json", HookSettings(b.RelayExe, "claude"))
		if err != nil {
			return err
		}
		a = append(a, "--mcp-config", mcp, "--settings", settings)
	}
	for _, d := range b.ExtraDirs {
		a = append(a, "--add-dir", d)
	}
	if b.Resume != "" {
		a = append(a, "-r", b.Resume)
	}
	prompt := b.promptWithImages(b.fullPrompt(false))
	if b.Complete && len(prompt) > maxArgPrompt {
		b.out.Stdin = prompt // claude -p reads the prompt from stdin
		prompt = ""
	} else {
		p, usedFile, err := b.argPrompt(prompt)
		if err != nil {
			return err
		}
		prompt = p
		if usedFile {
			a = append(a, "--add-dir", b.RunDir)
		}
	}
	if prompt != "" {
		a = append(a, "--", prompt)
	}
	b.out.Argv = a
	return nil
}

// ---------------------------------------------------------------- codex

func tomlStr(s string) string           { return compactJSON(s) } // JSON strings are valid TOML basic strings
func tomlArr(ss []string) string        { return compactJSON(ss) }
func tomlOverride(k, v string) []string { return []string{"-c", k + "=" + v} }

// buildCodex injects MCP and a notify hook with -c overrides (TOML values), so
// ~/.codex/config.toml is untouched. exec/resume subcommands lack --add-dir and
// -s, so those travel as -c overrides there.
func buildCodex(b *buildIn) error {
	a := []string{b.Bin}
	if b.headless() {
		a = append(a, "exec")
	}
	if b.Resume != "" {
		a = append(a, "resume")
	}
	if b.headless() {
		a = append(a, "--json")
	}
	if b.Complete {
		f, err := b.write("last-message.txt", nil)
		if err != nil {
			return err
		}
		b.out.LastMsgFile = f
		a = append(a, "--ephemeral", "--skip-git-repo-check", "-o", f)
	}
	if b.Model != "" {
		a = append(a, "-m", b.Model)
	}
	if b.hasRelay() {
		a = append(a, tomlOverride("mcp_servers.cc-engine.command", tomlStr(b.RelayExe))...)
		a = append(a, tomlOverride("mcp_servers.cc-engine.args", tomlArr(mcpArgs(b.Session)))...)
		// codex calls notify with the event JSON appended as the last argument.
		a = append(a, tomlOverride("notify", tomlArr([]string{b.RelayExe, "hook", "codex", "Stop"}))...)
	}
	if b.Complete && b.ReadOnly {
		a = append(a, tomlOverride("sandbox_mode", tomlStr("read-only"))...)
	}
	if len(b.ExtraDirs) > 0 {
		if b.Resume != "" {
			a = append(a, tomlOverride("sandbox_workspace_write.writable_roots", tomlArr(b.ExtraDirs))...)
		} else {
			for _, d := range b.ExtraDirs {
				a = append(a, "--add-dir", d)
			}
		}
	}
	for _, im := range b.Images {
		a = append(a, "-i", im)
	}
	prompt := b.fullPrompt(true)
	var pos []string
	if b.Resume != "" {
		pos = append(pos, b.Resume)
	}
	if b.Complete && len(prompt) > maxArgPrompt {
		b.out.Stdin = prompt // codex exec reads instructions from stdin when no prompt is given
	} else {
		p, usedFile, err := b.argPrompt(prompt)
		if err != nil {
			return err
		}
		if usedFile {
			a = append(a, tomlOverride("sandbox_workspace_write.writable_roots", tomlArr(append(append([]string{}, b.ExtraDirs...), b.RunDir)))...)
		}
		if p != "" {
			pos = append(pos, p)
		}
	}
	if len(pos) > 0 {
		a = append(a, "--")
		a = append(a, pos...)
	}
	b.out.Argv = a
	return nil
}

// ---------------------------------------------------------------- opencode

// openCodeConfig is the OPENCODE_CONFIG_CONTENT payload: an inline config that
// opencode merges over the user's own, never written to disk by us.
func openCodeConfig(b *buildIn, pluginURL string) map[string]any {
	cfg := map[string]any{}
	if b.hasRelay() {
		cfg["mcp"] = map[string]any{"cc-engine": map[string]any{
			"type": "local", "enabled": true,
			"command": append([]string{b.RelayExe}, mcpArgs(b.Session)...),
		}}
		if pluginURL != "" {
			cfg["plugin"] = []string{pluginURL}
		}
	}
	perm := map[string]any{}
	if len(b.ExtraDirs) > 0 {
		ext := map[string]any{}
		for _, d := range b.ExtraDirs {
			ext[filepath.ToSlash(d)+"/**"] = "allow"
		}
		perm["external_directory"] = ext
	}
	if b.Complete && b.ReadOnly {
		perm["edit"] = "deny"
		perm["bash"] = "deny"
	}
	if len(perm) > 0 {
		cfg["permission"] = perm
	}
	if !b.headless() && b.Model != "" {
		cfg["model"] = b.Model // the TUI has no --model flag
	}
	return cfg
}

func buildOpenCode(b *buildIn) error {
	pluginURL := ""
	if b.hasRelay() {
		p, err := b.write("opencode-plugin.js", []byte(openCodePlugin(b.RelayExe)))
		if err != nil {
			return err
		}
		pluginURL = fileURL(p)
	}
	if cfg := openCodeConfig(b, pluginURL); len(cfg) > 0 {
		b.env("OPENCODE_CONFIG_CONTENT=" + compactJSON(cfg))
	}
	prompt := b.fullPrompt(true)
	if b.headless() {
		prompt = b.withDirsHint(prompt)
	}
	var a []string
	if b.headless() {
		a = []string{b.Bin, "run", "--format", "json"}
		if b.Model != "" {
			a = append(a, "-m", b.Model)
		}
		if b.Resume != "" {
			a = append(a, "-s", b.Resume)
		}
		for _, im := range b.Images {
			a = append(a, "-f", im)
		}
		p, usedFile, err := b.argPrompt(prompt)
		if err != nil {
			return err
		}
		if usedFile {
			a = append(a, "-f", filepath.Join(b.RunDir, "prompt.md"))
			p = "Follow the instructions in the attached file prompt.md."
		}
		if strings.HasPrefix(p, "-") {
			p = " " + p
		}
		if p != "" {
			a = append(a, p)
		}
	} else {
		a = []string{b.Bin}
		if b.Resume != "" {
			a = append(a, "-s", b.Resume)
		}
		p, _, err := b.argPrompt(b.promptWithImages(prompt))
		if err != nil {
			return err
		}
		if p != "" {
			a = append(a, "--prompt", p)
		}
	}
	b.out.Argv = a
	return nil
}

// openCodePlugin is a tiny opencode plugin forwarding events to the relay.
// Written under RunDir and loaded through the inline config (unverified API
// surface: it only uses the documented "event" and "tool.execute.*" hooks).
func openCodePlugin(relayExe string) string {
	return `import { spawnSync } from "node:child_process";
const RELAY = ` + compactJSON(relayExe) + `;
function emit(name, payload) {
  try {
    spawnSync(RELAY, ["hook", "opencode", name], { input: JSON.stringify(payload ?? {}), timeout: 5000, windowsHide: true });
  } catch (_) {}
}
export const CcEngine = async () => ({
  event: async ({ event }) => {
    const t = event && event.type;
    if (t === "session.created") emit("SessionStart", event);
    else if (t === "session.idle") emit("Stop", event);
    else if (t === "session.deleted") emit("SessionEnd", event);
  },
  "tool.execute.before": async (input, output) => emit("PreToolUse", { input, args: output && output.args }),
  "tool.execute.after": async (input, output) => emit("PostToolUse", { input, title: output && output.title }),
});
`
}

// ---------------------------------------------------------------- agy

// buildAgy: agy's --settings accepts no MCP or hook keys and "agy mcp add" is
// persistent, so cc-engine MCP/hooks are NOT injected for agy (documented gap).
func buildAgy(b *buildIn) error {
	a := []string{b.Bin}
	if b.Model != "" {
		a = append(a, "--model", b.Model)
	}
	for _, d := range b.ExtraDirs {
		a = append(a, "--add-dir", d)
	}
	if b.Resume != "" {
		a = append(a, "--conversation", b.Resume)
	}
	prompt := b.promptWithImages(b.fullPrompt(true))
	p, usedFile, err := b.argPrompt(prompt)
	if err != nil {
		return err
	}
	if usedFile {
		a = append(a, "--add-dir", b.RunDir)
	}
	if b.headless() {
		if b.Complete && b.ReadOnly {
			a = append(a, "--mode", "plan")
		}
		a = append(a, "--output-format", "stream-json", "-p", p)
	} else if p != "" {
		a = append(a, "-i", p)
	}
	b.out.Argv = a
	return nil
}
