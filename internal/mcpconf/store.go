// Package mcpconf is cc-engine's unified MCP server registry: one plaintext
// JSON file (paths.Home()/mcp.json, mode 0600, written atomically) that holds
// the user's MCP servers, which agents/projects they apply to, and where they
// were imported from. Launch injection (internal/agents, internal/acp) reads it
// per session; nothing here ever writes to an agent's own config.
//
// Secrets (env values, headers) are stored in the clear on purpose: cc-engine's
// other state files are not encrypted either, and the file is user-only.
//
// OWNER: agent "mcpconf" (MCP management backend).
package mcpconf

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/patyhank/cc-engine/internal/fsshare"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Transports.
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
	TransportSSE   = "sse"
)

// SelfName is cc-engine's own MCP server; it always wins over a user entry.
const SelfName = "cc-engine"

// Server is one MCP server definition.
type Server struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport"` // stdio | http | sse
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Enabled   bool              `json:"enabled"`
	Agents    []model.AgentID   `json:"agents,omitempty"`   // empty = all agents
	Projects  []model.ID        `json:"projects,omitempty"` // empty = all projects
	// Source records where an imported server came from ("claude:~/.claude.json",
	// "codex:~/.codex/config.toml", ...); empty for servers added by hand.
	Source string `json:"source,omitempty"`
}

// Validate checks the fields a launch needs.
func (s Server) Validate() error {
	if strings.TrimSpace(s.Name) == "" {
		return errors.New("mcpconf: server needs a name")
	}
	switch s.Transport {
	case TransportStdio:
		if strings.TrimSpace(s.Command) == "" {
			return fmt.Errorf("mcpconf: %s: stdio server needs a command", s.Name)
		}
	case TransportHTTP, TransportSSE:
		if strings.TrimSpace(s.URL) == "" {
			return fmt.Errorf("mcpconf: %s: %s server needs a url", s.Name, s.Transport)
		}
	default:
		return fmt.Errorf("mcpconf: %s: unknown transport %q", s.Name, s.Transport)
	}
	return nil
}

// AppliesTo reports whether the server is enabled for the agent and project.
func (s Server) AppliesTo(agent model.AgentID, project model.ID) bool {
	if !s.Enabled || s.Name == SelfName {
		return false
	}
	if len(s.Agents) > 0 && !hasAgent(s.Agents, agent) {
		return false
	}
	if len(s.Projects) > 0 {
		ok := false
		for _, p := range s.Projects {
			if p == project && project != "" {
				ok = true
			}
		}
		return ok
	}
	return true
}

// NativeTo reports whether the agent already loads this server from its own
// config (it was imported from there), so injecting it again would load it twice.
func (s Server) NativeTo(agent model.AgentID) bool {
	return SourceAgent(s.Source) == agent
}

// SourceAgent is the agent a Source string belongs to ("" for none).
func SourceAgent(source string) model.AgentID {
	i := strings.IndexByte(source, ':')
	if i <= 0 {
		return ""
	}
	return model.AgentID(source[:i])
}

func hasAgent(l []model.AgentID, a model.AgentID) bool {
	for _, x := range l {
		if x == a {
			return true
		}
	}
	return false
}

// fileMu serializes read-modify-write cycles across every Store of the process.
var fileMu sync.Mutex

// Store is the mcp.json file.
type Store struct{ path string }

type fileDoc struct {
	Servers []Server `json:"servers"`
}

// Open returns the store at paths.Home()/mcp.json (nothing is created until Save).
func Open() *Store { return &Store{path: filepath.Join(paths.Home(), "mcp.json")} }

// OpenAt is Open for an explicit file (tests).
func OpenAt(path string) *Store { return &Store{path: path} }

// Path is the backing file.
func (st *Store) Path() string { return st.path }

func (st *Store) load() ([]Server, error) {
	data, err := fsshare.ReadFile(st.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, nil
	}
	var d fileDoc
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("mcpconf: %s: %w", st.path, err)
	}
	return d.Servers, nil
}

// write replaces the file atomically (temp file in the same directory, mode
// 0600, then rename).
func (st *Store) write(list []Server) error {
	sort.SliceStable(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	if list == nil {
		list = []Server{}
	}
	data, err := json.MarshalIndent(fileDoc{Servers: list}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(st.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".mcp-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil && !isWindows() {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, st.path)
}

func isWindows() bool { return os.PathSeparator == '\\' }

// List returns every server sorted by name.
func (st *Store) List() ([]Server, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	l, err := st.load()
	sort.SliceStable(l, func(i, j int) bool { return l[i].Name < l[j].Name })
	return l, err
}

// Get returns the server called name.
func (st *Store) Get(name string) (Server, bool) {
	l, _ := st.List()
	for _, s := range l {
		if s.Name == name {
			return s, true
		}
	}
	return Server{}, false
}

// Save adds or replaces (by name) a server.
func (st *Store) Save(s Server) error {
	s.Name = strings.TrimSpace(s.Name)
	if s.Transport == "" {
		if s.URL != "" && s.Command == "" {
			s.Transport = TransportHTTP
		} else {
			s.Transport = TransportStdio
		}
	}
	if err := s.Validate(); err != nil {
		return err
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	l, err := st.load()
	if err != nil {
		return err
	}
	for i := range l {
		if l[i].Name == s.Name {
			l[i] = s
			return st.write(l)
		}
	}
	return st.write(append(l, s))
}

// Delete removes the server called name (no error when absent).
func (st *Store) Delete(name string) error {
	fileMu.Lock()
	defer fileMu.Unlock()
	l, err := st.load()
	if err != nil {
		return err
	}
	out := l[:0]
	for _, s := range l {
		if s.Name != name {
			out = append(out, s)
		}
	}
	return st.write(out)
}

// ForSession lists the enabled servers that apply to the agent and project.
func (st *Store) ForSession(agent model.AgentID, project model.ID) []Server {
	l, _ := st.List()
	var out []Server
	for _, s := range l {
		if s.AppliesTo(agent, project) {
			out = append(out, s)
		}
	}
	return out
}

// Injectable is ForSession minus the servers the agent already loads from its
// own config (see NativeTo); these are the ones a launch must inject.
func (st *Store) Injectable(agent model.AgentID, project model.ID) (inject, native []Server) {
	for _, s := range st.ForSession(agent, project) {
		if s.NativeTo(agent) {
			native = append(native, s)
		} else {
			inject = append(inject, s)
		}
	}
	return inject, native
}
