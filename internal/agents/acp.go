package agents

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/mcpconf"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ProtocolACP is LaunchRequest.Protocol / LaunchPlan.Protocol for the Agent
// Client Protocol.
const ProtocolACP = "acp"

// buildACP prepares an ACP launch for agy, opencode and grok.
//
// Everything cc-engine used to inject through config files or env overlays
// travels inside the protocol instead: the MCP relay is handed to session/new
// (plan.ACP.MCP), resume is session/load, and state/approvals are observed
// natively, so no hook plugin, agy mcp_config.json overlay or GROK_HOME overlay
// is needed (those builders remain for native-CLI launches). Zero footprint.
//
// grok: "grok agent stdio" is the ACP server. Its --plugin-dir ("for this
// process only", hooks/MCP active without a prompt) exists on "grok agent"
// but NOT on the main "grok" CLI (verified on 1.0.59), so the TUI still needs
// the GROK_HOME overlay while ACP sessions need neither.
func buildACP(b *buildIn) error {
	var a []string
	switch b.Agent {
	case model.AgentAgy:
		a = []string{b.Bin, "acp"}
		for _, d := range b.ExtraDirs {
			a = append(a, "--add-dir", d)
		}
	case model.AgentOpenCode:
		a = []string{b.Bin, "acp"}
		if cfg := openCodeACPConfig(b); len(cfg) > 0 {
			b.env("OPENCODE_CONFIG_CONTENT=" + compactJSON(cfg))
		}
	case model.AgentGrok:
		a = []string{b.Bin, "agent", "stdio"}
		if b.Model != "" {
			a = append(a, "-m", b.Model)
		}
	default:
		return fmt.Errorf("agents: %s has no ACP mode", b.Agent)
	}
	b.out.Argv = a
	b.out.Protocol = ProtocolACP
	spec := &core.ACPSpec{
		Session: b.Session, Prompt: b.Prompt, Images: b.Images, Resume: b.Resume,
		Model: b.Model, ExtraDirs: b.ExtraDirs,
	}
	if b.Agent == model.AgentGrok {
		spec.Model = "" // already on the command line
	}
	if b.hasRelay() {
		env := map[string]string{"CCE_SESSION": string(b.Session)}
		if b.Task != "" {
			env["CCE_TASK_ID"] = string(b.Task)
			env["CCE_DEPTH"] = fmt.Sprint(b.Depth)
		}
		spec.MCP = []core.MCPServer{{Name: mcpconf.SelfName, Command: b.RelayExe, Args: mcpArgs(b.Session), Env: env}}
	}
	// User servers follow; http/sse ones are dropped by the ACP host when the
	// agent lacks mcpCapabilities.http/sse. The relay keeps its name.
	for _, s := range b.userMCP(nil) {
		spec.MCP = append(spec.MCP, toCoreMCP(s))
	}
	b.out.ACP = spec
	return nil
}

// openCodeACPConfig is the OPENCODE_CONFIG_CONTENT of an ACP session: only
// permissions for the project's other folders (MCP comes with session/new).
func openCodeACPConfig(b *buildIn) map[string]any {
	cfg := map[string]any{}
	if len(b.ExtraDirs) > 0 {
		ext := map[string]any{}
		for _, d := range b.ExtraDirs {
			ext[strings.TrimRight(filepath.ToSlash(d), "/")+"/**"] = "allow"
		}
		cfg["permission"] = map[string]any{"external_directory": ext}
	}
	return cfg
}

// UsesACP reports whether launches of agent should request Protocol "acp".
func UsesACP(id model.AgentID) bool { return id.UsesACP() }
