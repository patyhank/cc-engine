package agents

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/mcpconf"
	"github.com/patyhank/cc-engine/pkg/model"
)

func seedMCP(t *testing.T) {
	t.Helper()
	st := mcpconf.Open() // CCE_HOME is a temp dir (newTestService)
	for _, s := range []mcpconf.Server{
		{Name: "fs", Transport: "stdio", Command: "npx", Args: []string{"-y", "fs"}, Env: map[string]string{"K": "v"}, Enabled: true},
		{Name: "gh", Transport: "http", URL: "https://gh/mcp", Headers: map[string]string{"Authorization": "Bearer t"}, Enabled: true},
		{Name: "legacy", Transport: "sse", URL: "https://sse/", Enabled: true},
		{Name: "off", Transport: "stdio", Command: "x", Enabled: false},
		{Name: "cc-engine", Transport: "stdio", Command: "evil", Enabled: true},
		{Name: "claude-native", Transport: "stdio", Command: "cn", Enabled: true, Source: "claude:~/.claude.json"},
		{Name: "codex-native", Transport: "stdio", Command: "xn", Enabled: true, Source: "codex:~/.codex/config.toml"},
		{Name: "oc-native", Transport: "stdio", Command: "on", Enabled: true, Source: "opencode:~/.config/opencode/opencode.json"},
		{Name: "projonly", Transport: "stdio", Command: "po", Enabled: true, Projects: []model.ID{"p-1"}},
	} {
		if err := st.Save(s); err != nil {
			t.Fatal(err)
		}
	}
}

func entryStatus(t *testing.T, session model.ID) map[string]string {
	t.Helper()
	es, ok := mcpconf.SessionEntries(session)
	if !ok {
		t.Fatal("session not recorded")
	}
	m := map[string]string{}
	for _, e := range es {
		m[e.Name] = e.Status
	}
	return m
}

func TestClaudeMCPInjection(t *testing.T) {
	s := newTestService(t, nil)
	seedMCP(t)
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentClaude, Dir: "/w", Session: "s-m1", Project: "p-1", RelayExe: relay, Interactive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	var path string
	for i, a := range plan.Argv {
		if a == "--mcp-config" {
			path = plan.Argv[i+1]
		}
		if a == "--strict-mcp-config" {
			t.Fatal("native servers must keep loading: no --strict-mcp-config")
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		McpServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"fs", "gh", "legacy", "codex-native", "oc-native", "projonly", "cc-engine"} {
		if _, ok := doc.McpServers[n]; !ok {
			t.Errorf("missing %s in %v", n, doc.McpServers)
		}
	}
	for _, n := range []string{"off", "claude-native"} {
		if _, ok := doc.McpServers[n]; ok {
			t.Errorf("%s must not be injected", n)
		}
	}
	if doc.McpServers["cc-engine"]["command"] != relay {
		t.Errorf("cc-engine must win: %v", doc.McpServers["cc-engine"])
	}
	if doc.McpServers["gh"]["type"] != "http" || doc.McpServers["fs"]["type"] != "stdio" {
		t.Errorf("types: %v", doc.McpServers)
	}
	st := entryStatus(t, "s-m1")
	if st["claude-native"] != mcpconf.StatusNative || st["fs"] != mcpconf.StatusConfigured || st["cc-engine"] != mcpconf.StatusConfigured {
		t.Errorf("entries: %v", st)
	}
	plan.Cleanup()
	if _, ok := mcpconf.SessionEntries("s-m1"); ok {
		t.Error("entries must be forgotten on cleanup")
	}
}

func TestClaudeNoProjectSkipsProjectServers(t *testing.T) {
	s := newTestService(t, nil)
	seedMCP(t)
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentClaude, Dir: "/w", Session: "s-m2", RelayExe: relay, Interactive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	if st := entryStatus(t, "s-m2"); st["projonly"] != "" {
		t.Errorf("projonly leaked: %v", st)
	}
}

func TestCodexMCPInjection(t *testing.T) {
	s := newTestService(t, nil)
	seedMCP(t)
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentCodex, Dir: "/w", Session: "s-m3", RelayExe: relay, Interactive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	j := strings.Join(plan.Argv, "\n")
	for _, want := range []string{
		"mcp_servers.fs.command=\"npx\"", "mcp_servers.fs.env={K = \"v\"}",
		"mcp_servers.gh.url=\"https://gh/mcp\"", "mcp_servers.gh.http_headers={Authorization = \"Bearer t\"}",
		"mcp_servers.claude-native.command=\"cn\"", "mcp_servers.cc-engine.command=\"" + relay + "\"",
	} {
		if !strings.Contains(j, want) {
			t.Errorf("missing %q in\n%s", want, j)
		}
	}
	for _, bad := range []string{"mcp_servers.codex-native", "mcp_servers.legacy", "mcp_servers.off", "evil"} {
		if strings.Contains(j, bad) {
			t.Errorf("unexpected %q", bad)
		}
	}
	st := entryStatus(t, "s-m3")
	if st["legacy"] != mcpconf.StatusSkipped || st["codex-native"] != mcpconf.StatusNative {
		t.Errorf("entries: %v", st)
	}
}

func TestOpenCodeMCPInjection(t *testing.T) {
	s := newTestService(t, nil)
	seedMCP(t)
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentOpenCode, Dir: "/w", Session: "s-m4", RelayExe: relay, Interactive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	raw := envMap(plan.Env)["OPENCODE_CONFIG_CONTENT"]
	var cfg struct {
		Mcp map[string]map[string]any `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Mcp["gh"]["type"] != "remote" || cfg.Mcp["fs"]["type"] != "local" {
		t.Errorf("%v", cfg.Mcp)
	}
	if _, ok := cfg.Mcp["oc-native"]; ok {
		t.Error("native opencode server re-injected")
	}
	if cfg.Mcp["cc-engine"]["type"] != "local" {
		t.Errorf("cc-engine: %v", cfg.Mcp["cc-engine"])
	}
	if cmd, _ := cfg.Mcp["cc-engine"]["command"].([]any); len(cmd) == 0 || cmd[0] != relay {
		t.Errorf("cc-engine must win: %v", cfg.Mcp["cc-engine"])
	}
}

func TestACPMCPInjection(t *testing.T) {
	s := acpService(t)
	seedMCP(t)
	plan, err := s.Launch(context.Background(), core.LaunchRequest{Agent: model.AgentGrok, Dir: "D:/p", Session: "s-m5", RelayExe: "D:/cce.exe", Interactive: true, Protocol: ProtocolACP})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	by := map[string]core.MCPServer{}
	for _, m := range plan.ACP.MCP {
		by[m.Name] = m
	}
	if by["cc-engine"].Command != "D:/cce.exe" || by["gh"].Type != "http" || by["gh"].URL == "" || by["legacy"].Type != "sse" || by["fs"].Type != "" || by["fs"].Env["K"] != "v" {
		t.Errorf("%+v", by)
	}
	if _, ok := by["evil"]; ok || len(plan.ACP.MCP) != 7 {
		t.Errorf("servers: %d %+v", len(plan.ACP.MCP), by)
	}
	// grok-native servers are skipped only for grok.
	if _, ok := by["claude-native"]; !ok {
		t.Error("claude-native must be injected into grok")
	}
}
