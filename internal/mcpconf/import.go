package mcpconf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/patyhank/cc-engine/internal/fsshare"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Importers read the MCP sections of the agents' own configs, strictly
// read-only: only mcpServers / mcp_servers / mcp keys are kept, credential
// files (~/.claude/.credentials.json, auth.json, ...) are never opened, and
// nothing is ever written back.

// Folder is a project folder, used to pick up folder-scoped servers
// (<folder>/.mcp.json and ~/.claude.json projects[<folder>]).
type Folder struct {
	Path    string
	Project model.ID
}

// Candidate is a server found in an agent's config.
type Candidate struct {
	Server
	Agent    model.AgentID `json:"agent"`    // agent whose config it was found in
	Imported bool          `json:"imported"` // a server with this name is already in the store
}

// Discover lists the servers found under home for the given project folders.
func Discover(home string, folders []Folder) []Server {
	var out []Server
	out = append(out, claudeServers(home, folders)...)
	out = append(out, tomlServers(filepath.Join(home, ".codex", "config.toml"), "codex", "~/.codex/config.toml")...)
	out = append(out, openCodeServers(home)...)
	out = append(out, agyServers(home)...)
	out = append(out, tomlServers(filepath.Join(home, ".grok", "config.toml"), "grok", "~/.grok/config.toml")...)
	var res []Server
	for _, s := range out {
		if s.Name == "" || s.Name == SelfName || s.Validate() != nil {
			continue
		}
		s.Enabled = true
		res = append(res, s)
	}
	return res
}

func userHome() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}

// Candidates lists importable servers and marks those already in the store.
func (st *Store) Candidates(folders []Folder) []Candidate {
	have := map[string]bool{}
	cur, _ := st.List()
	for _, s := range cur {
		have[s.Name] = true
	}
	var out []Candidate
	for _, s := range Discover(userHome(), folders) {
		out = append(out, Candidate{Server: s, Agent: SourceAgent(s.Source), Imported: have[s.Name]})
	}
	return out
}

// Import adds the named candidates (Enabled, all agents; folder-scoped ones keep
// their project). When several sources define a name the first one wins.
// Names already in the store are left alone. It returns the names added.
func (st *Store) Import(names []string, folders []Folder) ([]string, error) {
	return st.importFrom(userHome(), names, folders)
}

func (st *Store) importFrom(home string, names []string, folders []Folder) ([]string, error) {
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	cur, err := st.List()
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, s := range cur {
		have[s.Name] = true
	}
	var added []string
	for _, s := range Discover(home, folders) {
		if !want[s.Name] || have[s.Name] {
			continue
		}
		s.Enabled, s.Agents = true, nil
		if err := st.Save(s); err != nil {
			return added, err
		}
		have[s.Name] = true
		added = append(added, s.Name)
	}
	return added, nil
}

// ---------------------------------------------------------------- claude

func claudeServers(home string, folders []Folder) []Server {
	var out []Server
	src := "claude:~/.claude.json"
	if data, err := fsshare.ReadFile(filepath.Join(home, ".claude.json")); err == nil {
		var doc struct {
			McpServers map[string]json.RawMessage `json:"mcpServers"`
			Projects   map[string]struct {
				McpServers map[string]json.RawMessage `json:"mcpServers"`
			} `json:"projects"`
		}
		if json.Unmarshal(data, &doc) == nil {
			out = append(out, jsonServers(doc.McpServers, src, "", nil)...)
			keys := make([]string, 0, len(doc.Projects))
			for k := range doc.Projects {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, key := range keys {
				for _, f := range folders {
					if samePath(key, f.Path) {
						out = append(out, jsonServers(doc.Projects[key].McpServers, src+"["+key+"]", "", projectsOf(f))...)
					}
				}
			}
		}
	}
	for _, f := range folders {
		p := filepath.Join(f.Path, ".mcp.json")
		data, err := fsshare.ReadFile(p)
		if err != nil {
			continue
		}
		var doc struct {
			McpServers map[string]json.RawMessage `json:"mcpServers"`
		}
		if json.Unmarshal(data, &doc) == nil {
			out = append(out, jsonServers(doc.McpServers, "claude:"+filepath.ToSlash(p), "", projectsOf(f))...)
		}
	}
	return out
}

func projectsOf(f Folder) []model.ID {
	if f.Project == "" {
		return nil
	}
	return []model.ID{f.Project}
}

func samePath(a, b string) bool {
	n := func(p string) string {
		return strings.ToLower(strings.TrimRight(filepath.ToSlash(filepath.Clean(p)), "/"))
	}
	return n(a) == n(b)
}

// ---------------------------------------------------------------- shared JSON entries

// rawServer is the union of the JSON dialects (claude, agy/gemini, opencode).
type rawServer struct {
	Type        string          `json:"type"`
	Command     json.RawMessage `json:"command"`
	Args        []any           `json:"args"`
	Env         map[string]any  `json:"env"`
	Environment map[string]any  `json:"environment"`
	URL         string          `json:"url"`
	ServerURL   string          `json:"serverUrl"`
	HTTPURL     string          `json:"httpUrl"`
	Headers     map[string]any  `json:"headers"`
}

// jsonServers converts name -> raw entries. urlDefault is the transport of a
// bare "url" without any type ("" = http).
func jsonServers(m map[string]json.RawMessage, source, urlDefault string, projects []model.ID) []Server {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []Server
	for _, n := range names {
		var r rawServer
		if json.Unmarshal(m[n], &r) != nil {
			continue
		}
		s := Server{Name: n, Source: source, Projects: projects, Env: strMap(r.Env), Headers: strMap(r.Headers)}
		if len(s.Env) == 0 {
			s.Env = strMap(r.Environment)
		}
		// command: a string, or (opencode) an array [cmd, args...].
		var cmdStr string
		var cmdArr []string
		if json.Unmarshal(r.Command, &cmdStr) == nil && cmdStr != "" {
			s.Command, s.Args = cmdStr, anyStrings(r.Args)
		} else if json.Unmarshal(r.Command, &cmdArr) == nil && len(cmdArr) > 0 {
			s.Command, s.Args = cmdArr[0], cmdArr[1:]
		}
		url := firstNonEmpty(r.URL, r.ServerURL, r.HTTPURL)
		switch {
		case s.Command != "" && url == "":
			s.Transport = TransportStdio
		case url != "":
			s.URL = url
			switch {
			case r.Type == "sse":
				s.Transport = TransportSSE
			case r.Type != "" || r.HTTPURL != "" || r.ServerURL != "":
				s.Transport = TransportHTTP // http, remote, streamable-http
			case urlDefault != "":
				s.Transport = urlDefault
			default:
				s.Transport = TransportHTTP
			}
		default:
			continue
		}
		out = append(out, s)
	}
	return out
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

func strMap(m map[string]any) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = fmt.Sprint(v)
	}
	return out
}

func anyStrings(a []any) []string {
	var out []string
	for _, v := range a {
		out = append(out, fmt.Sprint(v))
	}
	return out
}

// ---------------------------------------------------------------- codex / grok (TOML)

// tomlServers reads [mcp_servers.<name>] tables. Both codex and grok use this
// layout; only that table is read from the file.
func tomlServers(path, agent, label string) []Server {
	data, err := fsshare.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		McpServers map[string]map[string]any `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(string(data), &doc); err != nil {
		return nil
	}
	names := make([]string, 0, len(doc.McpServers))
	for n := range doc.McpServers {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []Server
	for _, n := range names {
		t := doc.McpServers[n]
		s := Server{Name: n, Source: agent + ":" + label}
		if v, ok := t["command"].(string); ok {
			s.Command = v
		}
		if a, ok := t["args"].([]any); ok {
			s.Args = anyStrings(a)
		}
		if e, ok := t["env"].(map[string]any); ok {
			s.Env = strMap(e)
		}
		if u, ok := t["url"].(string); ok && u != "" {
			s.URL = u
			s.Transport = TransportHTTP
			if h, ok := t["http_headers"].(map[string]any); ok {
				s.Headers = strMap(h)
			}
		} else if s.Command != "" {
			s.Transport = TransportStdio
		} else {
			continue
		}
		out = append(out, s)
	}
	return out
}

// ---------------------------------------------------------------- opencode

func openCodeServers(home string) []Server {
	dirs := []string{filepath.Join(home, ".config", "opencode")}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		dirs = append(dirs, filepath.Join(x, "opencode"))
	}
	for _, d := range dirs {
		for _, f := range []string{"opencode.jsonc", "opencode.json"} {
			data, err := fsshare.ReadFile(filepath.Join(d, f))
			if err != nil {
				continue
			}
			var doc struct {
				Mcp map[string]json.RawMessage `json:"mcp"`
			}
			if json.Unmarshal(StripJSONC(data), &doc) != nil {
				continue
			}
			return jsonServers(doc.Mcp, "opencode:~/.config/opencode/"+f, "", nil)
		}
	}
	return nil
}

// ---------------------------------------------------------------- agy

func agyServers(home string) []Server {
	var out []Server
	for _, f := range []struct{ rel, label string }{
		{".gemini/config/mcp_config.json", "~/.gemini/config/mcp_config.json"},
		{".gemini/settings.json", "~/.gemini/settings.json"},
	} {
		data, err := fsshare.ReadFile(filepath.Join(home, filepath.FromSlash(f.rel)))
		if err != nil {
			continue
		}
		var doc struct {
			McpServers map[string]json.RawMessage `json:"mcpServers"`
		}
		if json.Unmarshal(StripJSONC(data), &doc) != nil {
			continue
		}
		// gemini treats a bare "url" as SSE.
		out = append(out, jsonServers(doc.McpServers, "agy:"+f.label, TransportSSE, nil)...)
	}
	return out
}

// ---------------------------------------------------------------- JSONC

// StripJSONC removes // and /* */ comments and trailing commas, leaving string
// contents untouched.
func StripJSONC(in []byte) []byte {
	var out bytes.Buffer
	n := len(in)
	for i := 0; i < n; i++ {
		c := in[i]
		switch {
		case c == '"':
			out.WriteByte(c)
			for i++; i < n; i++ {
				out.WriteByte(in[i])
				if in[i] == '\\' && i+1 < n {
					i++
					out.WriteByte(in[i])
				} else if in[i] == '"' {
					break
				}
			}
		case c == '/' && i+1 < n && in[i+1] == '/':
			for i < n && in[i] != '\n' {
				i++
			}
			if i < n {
				out.WriteByte('\n')
			}
		case c == '/' && i+1 < n && in[i+1] == '*':
			i += 2
			for i+1 < n && !(in[i] == '*' && in[i+1] == '/') {
				i++
			}
			i++
		case c == ',':
			j := i + 1
			for j < n && (in[j] == ' ' || in[j] == '\t' || in[j] == '\r' || in[j] == '\n') {
				j++
			}
			if j < n && (in[j] == '}' || in[j] == ']') {
				continue
			}
			out.WriteByte(c)
		default:
			out.WriteByte(c)
		}
	}
	return out.Bytes()
}
