package mcpconf

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/pkg/model"
)

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func byName(l []Server) map[string]Server {
	m := map[string]Server{}
	for _, s := range l {
		m[s.Name] = s
	}
	return m
}

func TestStoreCRUDAndPerms(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "mcp.json")
	st := OpenAt(p)
	if l, err := st.List(); err != nil || len(l) != 0 {
		t.Fatalf("empty: %v %v", l, err)
	}
	if err := st.Save(Server{Name: "x"}); err == nil {
		t.Fatal("stdio without command must fail")
	}
	if err := st.Save(Server{Name: "fs", Command: "npx", Args: []string{"-y", "fs"}, Env: map[string]string{"K": "secret"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(Server{Name: "web", URL: "https://x/mcp", Headers: map[string]string{"Authorization": "Bearer t"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Get("web")
	if got.Transport != TransportHTTP {
		t.Fatalf("transport inferred: %q", got.Transport)
	}
	raw, _ := os.ReadFile(p)
	if !strings.Contains(string(raw), "secret") {
		t.Fatal("env must be stored in plaintext")
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(p)
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", fi.Mode().Perm())
		}
	}
	if ents, _ := os.ReadDir(filepath.Dir(p)); len(ents) != 1 {
		t.Fatalf("temp file left behind: %v", ents)
	}
	// replace by name
	if err := st.Save(Server{Name: "fs", Command: "node", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	l, _ := st.List()
	if len(l) != 2 || byName(l)["fs"].Command != "node" {
		t.Fatalf("%+v", l)
	}
	if err := st.Delete("fs"); err != nil {
		t.Fatal(err)
	}
	if l, _ := st.List(); len(l) != 1 || l[0].Name != "web" {
		t.Fatalf("%+v", l)
	}
}

func TestForSessionFilters(t *testing.T) {
	st := OpenAt(filepath.Join(t.TempDir(), "mcp.json"))
	save := func(s Server) {
		if s.Transport == "" {
			s.Command = "c"
		}
		if err := st.Save(s); err != nil {
			t.Fatal(err)
		}
	}
	save(Server{Name: "all", Enabled: true})
	save(Server{Name: "off", Enabled: false})
	save(Server{Name: "claudeonly", Enabled: true, Agents: []model.AgentID{model.AgentClaude}})
	save(Server{Name: "p1", Enabled: true, Projects: []model.ID{"p-1"}})
	save(Server{Name: SelfName, Enabled: true})
	save(Server{Name: "native", Enabled: true, Source: "codex:~/.codex/config.toml"})
	names := func(l []Server) []string {
		var o []string
		for _, s := range l {
			o = append(o, s.Name)
		}
		return o
	}
	if got := names(st.ForSession(model.AgentClaude, "p-1")); !reflect.DeepEqual(got, []string{"all", "claudeonly", "native", "p1"}) {
		t.Fatalf("claude/p-1: %v", got)
	}
	if got := names(st.ForSession(model.AgentCodex, "")); !reflect.DeepEqual(got, []string{"all", "native"}) {
		t.Fatalf("codex: %v", got)
	}
	inj, nat := st.Injectable(model.AgentCodex, "")
	if !reflect.DeepEqual(names(inj), []string{"all"}) || !reflect.DeepEqual(names(nat), []string{"native"}) {
		t.Fatalf("injectable: %v native %v", names(inj), names(nat))
	}
}

func TestSourceAgent(t *testing.T) {
	if SourceAgent("claude:~/.claude.json") != model.AgentClaude || SourceAgent("") != "" || SourceAgent("manual") != "" {
		t.Fatal("SourceAgent")
	}
}

func TestDiscoverAllSources(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	proj := filepath.Join(t.TempDir(), "repo")
	other := filepath.Join(t.TempDir(), "unrelated")
	projKey := strings.ReplaceAll(proj, "\\", "/")
	writeFile(t, filepath.Join(home, ".claude.json"), fmt.Sprintf(`{
	  "oauthAccount": {"emailAddress": "must-not-matter"},
	  "mcpServers": {
	    "gh": {"type": "http", "url": "https://gh/mcp", "headers": {"Authorization": "Bearer x"}},
	    "fs": {"command": "npx", "args": ["-y", "fs"], "env": {"A": "1"}},
	    "legacy": {"type": "sse", "url": "https://sse/"},
	    "cc-engine": {"command": "cce"}
	  },
	  "projects": {
	    %q: {"mcpServers": {"scoped": {"command": "scoped-cmd"}}},
	    %q: {"mcpServers": {"nope": {"command": "x"}}}
	  }}`, projKey, other))
	writeFile(t, filepath.Join(proj, ".mcp.json"), `{"mcpServers": {"dotmcp": {"command": "dm", "args": ["a"]}}}`)
	writeFile(t, filepath.Join(home, ".codex", "config.toml"), `
model = "x"
[mcp_servers.node_repl]
command = "node"
args = ["r.js"]
[mcp_servers.node_repl.env]
FOO = "bar"
[mcp_servers.remote]
url = "https://codex/mcp"
http_headers = { "X-Key" = "v" }
`)
	writeFile(t, filepath.Join(home, ".config", "opencode", "opencode.jsonc"), `{
	  // comment with "quotes" and , }
	  "mcp": {
	    "oc-local": {"type": "local", "command": ["bun", "run", "srv"], "environment": {"E": "1"}, "enabled": true,},
	    "oc-remote": {"type": "remote", "url": "https://oc/mcp", "headers": {"H": "v"}}
	  } /* trailing */
	}`)
	writeFile(t, filepath.Join(home, ".gemini", "config", "mcp_config.json"), `{"mcpServers": {
	  "agy-stdio": {"command": "agy-srv", "args": ["x"]},
	  "agy-http": {"serverUrl": "https://agy/mcp"},
	  "cc-engine": {"command": "cce"}}}`)
	writeFile(t, filepath.Join(home, ".gemini", "settings.json"), `{"theme": "dark", "mcpServers": {
	  "gem-sse": {"url": "https://gem/sse"}, "gem-http": {"httpUrl": "https://gem/mcp"}}}`)
	writeFile(t, filepath.Join(home, ".grok", "config.toml"), `[mcp_servers.grokmcp]
command = "grok-srv"
`)
	// credentials must never be needed: a poisoned one is ignored.
	writeFile(t, filepath.Join(home, ".claude", ".credentials.json"), "{not json")

	got := byName(Discover(home, []Folder{{Path: proj, Project: "p-9"}}))
	want := map[string]struct {
		transport, source string
	}{
		"gh": {"http", "claude:~/.claude.json"}, "fs": {"stdio", "claude:~/.claude.json"}, "legacy": {"sse", "claude:~/.claude.json"},
		"scoped": {"stdio", "claude:"}, "dotmcp": {"stdio", "claude:"},
		"node_repl": {"stdio", "codex:~/.codex/config.toml"}, "remote": {"http", "codex:~/.codex/config.toml"},
		"oc-local": {"stdio", "opencode:"}, "oc-remote": {"http", "opencode:"},
		"agy-stdio": {"stdio", "agy:"}, "agy-http": {"http", "agy:"}, "gem-sse": {"sse", "agy:"}, "gem-http": {"http", "agy:"},
		"grokmcp": {"stdio", "grok:~/.grok/config.toml"},
	}
	for n, w := range want {
		s, ok := got[n]
		if !ok {
			t.Errorf("missing %s", n)
			continue
		}
		if s.Transport != w.transport || !strings.HasPrefix(s.Source, w.source) || !s.Enabled {
			t.Errorf("%s: %+v", n, s)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d servers, want %d: %v", len(got), len(want), got)
	}
	if _, ok := got["cc-engine"]; ok {
		t.Error("cc-engine must not be imported")
	}
	if _, ok := got["nope"]; ok {
		t.Error("server of an unrelated claude project imported")
	}
	if g := got["scoped"]; !reflect.DeepEqual(g.Projects, []model.ID{"p-9"}) {
		t.Errorf("scoped projects: %v", g.Projects)
	}
	if g := got["dotmcp"]; !reflect.DeepEqual(g.Projects, []model.ID{"p-9"}) || !reflect.DeepEqual(g.Args, []string{"a"}) {
		t.Errorf("dotmcp: %+v", g)
	}
	if g := got["gh"]; g.Headers["Authorization"] != "Bearer x" {
		t.Errorf("gh headers: %+v", g)
	}
	if g := got["node_repl"]; g.Command != "node" || g.Env["FOO"] != "bar" || !reflect.DeepEqual(g.Args, []string{"r.js"}) {
		t.Errorf("node_repl: %+v", g)
	}
	if g := got["remote"]; g.Headers["X-Key"] != "v" {
		t.Errorf("remote: %+v", g)
	}
	if g := got["oc-local"]; g.Command != "bun" || !reflect.DeepEqual(g.Args, []string{"run", "srv"}) || g.Env["E"] != "1" {
		t.Errorf("oc-local: %+v", g)
	}
}

func TestImportAndCandidates(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".codex", "config.toml"), "[mcp_servers.a]\ncommand = \"a\"\n[mcp_servers.b]\ncommand = \"b\"\n")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	st := OpenAt(filepath.Join(t.TempDir(), "mcp.json"))
	added, err := st.Import([]string{"a", "missing"}, nil)
	if err != nil || !reflect.DeepEqual(added, []string{"a"}) {
		t.Fatalf("%v %v", added, err)
	}
	a, _ := st.Get("a")
	if !a.Enabled || len(a.Agents) != 0 || a.Source != "codex:~/.codex/config.toml" {
		t.Fatalf("%+v", a)
	}
	c := st.Candidates(nil)
	if len(c) != 2 || !c[0].Imported || c[1].Imported {
		t.Fatalf("%+v", c)
	}
	if added, _ := st.Import([]string{"a"}, nil); len(added) != 0 {
		t.Fatal("re-import must be a no-op")
	}
}

func TestStripJSONC(t *testing.T) {
	in := "{\n // c\n \"u\": \"http://x//y,}\", /* b */ \"a\": [1,2,],\n}"
	var m map[string]any
	if err := json.Unmarshal(StripJSONC([]byte(in)), &m); err != nil || m["u"] != "http://x//y,}" {
		t.Fatalf("%v %v", m, err)
	}
}

func TestInjectFragments(t *testing.T) {
	stdio := Server{Name: "my srv", Transport: "stdio", Command: "npx", Args: []string{"-y", "x"}, Env: map[string]string{"K": "v"}}
	http := Server{Name: "gh", Transport: "http", URL: "https://x", Headers: map[string]string{"A": "b"}}
	sse := Server{Name: "s", Transport: "sse", URL: "https://s"}
	if e := ClaudeEntry(stdio); e["type"] != "stdio" || e["command"] != "npx" {
		t.Fatalf("%v", e)
	}
	if e := ClaudeEntry(http); e["type"] != "http" || e["url"] != "https://x" {
		t.Fatalf("%v", e)
	}
	if e := OpenCodeEntry(stdio); e["type"] != "local" || !reflect.DeepEqual(e["command"], []string{"npx", "-y", "x"}) {
		t.Fatalf("%v", e)
	}
	if e := OpenCodeEntry(sse); e["type"] != "remote" {
		t.Fatalf("%v", e)
	}
	a, ok := CodexOverrides(stdio)
	want := []string{"-c", `mcp_servers."my srv".command="npx"`, "-c", `mcp_servers."my srv".args=["-y","x"]`, "-c", `mcp_servers."my srv".env={K = "v"}`}
	if !ok || !reflect.DeepEqual(a, want) {
		t.Fatalf("%q", a)
	}
	a, ok = CodexOverrides(http)
	if !ok || a[1] != `mcp_servers.gh.url="https://x"` || a[3] != `mcp_servers.gh.http_headers={A = "b"}` {
		t.Fatalf("%q", a)
	}
	if _, ok := CodexOverrides(sse); ok {
		t.Fatal("codex has no sse")
	}
}
