package agents

import (
	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/mcpconf"
)

// User MCP servers (internal/mcpconf) are injected into every launch next to
// cc-engine's own relay: claude --mcp-config, codex -c mcp_servers.*, the
// opencode OPENCODE_CONFIG_CONTENT mcp block and ACP session/new mcpServers.
//
// Rules: cc-engine's own server wins a name clash; a server imported from the
// agent's own config (Source "<agent>:...") is not injected again for that
// agent, it already loads it; servers disabled for an agent that are native to
// it cannot be removed (zero footprint: the agent's config is never edited),
// they simply keep loading. Complete-mode (one-shot) launches get none.
// Native agy/grok TUI launches (overlay builders) get none either; those
// agents run over ACP.

// userMCP returns the servers to inject for this launch, filtered by
// supports (a non-empty return value is the reason a server is skipped), and
// records the session's server list for mcp.sessionServers.
func (b *buildIn) userMCP(supports func(mcpconf.Server) string) []mcpconf.Server {
	if b.Complete {
		return nil
	}
	var entries []mcpconf.SessionEntry
	if b.hasRelay() {
		entries = append(entries, mcpconf.SessionEntry{Name: mcpconf.SelfName, Status: mcpconf.StatusConfigured})
	}
	inject, native := mcpconf.Open().Injectable(b.Agent, b.Project)
	var out []mcpconf.Server
	for _, s := range inject {
		if supports != nil {
			if reason := supports(s); reason != "" {
				entries = append(entries, mcpconf.SessionEntry{Name: s.Name, Transport: s.Transport, Status: mcpconf.StatusSkipped, Detail: reason, Source: s.Source})
				continue
			}
		}
		out = append(out, s)
		entries = append(entries, mcpconf.SessionEntry{Name: s.Name, Transport: s.Transport, Status: mcpconf.StatusConfigured, Source: s.Source})
	}
	for _, s := range native {
		entries = append(entries, mcpconf.SessionEntry{Name: s.Name, Transport: s.Transport, Status: mcpconf.StatusNative, Detail: "loaded from the agent's own config", Source: s.Source})
	}
	mcpconf.RecordSession(b.Session, entries)
	session := b.Session
	b.after = append(b.after, func() { mcpconf.ForgetSession(session) })
	return out
}

// toCoreMCP converts a store server to the ACP launch plan form.
func toCoreMCP(s mcpconf.Server) core.MCPServer {
	m := core.MCPServer{Name: s.Name, Command: s.Command, Args: s.Args, Env: s.Env, URL: s.URL, Headers: s.Headers}
	if s.Transport == mcpconf.TransportHTTP || s.Transport == mcpconf.TransportSSE {
		m.Type = s.Transport
	}
	return m
}
