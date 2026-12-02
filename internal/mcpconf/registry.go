package mcpconf

import (
	"sort"
	"sync"

	"github.com/patyhank/cc-engine/pkg/model"
)

// Session entry statuses.
const (
	StatusConfigured = "configured" // injected into the launch
	StatusNative     = "native"     // loaded by the agent from its own config
	StatusSkipped    = "skipped"    // not injected (see Detail)
)

// SessionEntry is one MCP server of a launched session.
type SessionEntry struct {
	Name      string `json:"name"`
	Transport string `json:"transport,omitempty"`
	Status    string `json:"status"`
	Detail    string `json:"detail,omitempty"`
	Source    string `json:"source,omitempty"`
}

var (
	regMu sync.Mutex
	reg   = map[model.ID][]SessionEntry{}
)

// RecordSession remembers what a launch injected (for mcp.sessionServers).
func RecordSession(session model.ID, entries []SessionEntry) {
	regMu.Lock()
	defer regMu.Unlock()
	reg[session] = append([]SessionEntry(nil), entries...)
}

// SetStatus updates one entry, e.g. when an ACP agent turns out not to support http.
func SetStatus(session model.ID, name, status, detail string) {
	regMu.Lock()
	defer regMu.Unlock()
	for i := range reg[session] {
		if reg[session][i].Name == name {
			reg[session][i].Status, reg[session][i].Detail = status, detail
		}
	}
}

// SessionEntries returns the recorded entries (ok false when none).
func SessionEntries(session model.ID) ([]SessionEntry, bool) {
	regMu.Lock()
	defer regMu.Unlock()
	e, ok := reg[session]
	out := append([]SessionEntry(nil), e...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, ok
}

// ForgetSession drops a session's entries.
func ForgetSession(session model.ID) {
	regMu.Lock()
	defer regMu.Unlock()
	delete(reg, session)
}
