package agents

// agy exception to zero-footprint (user approved, agy ONLY): agy's --settings
// rejects MCP/hook keys and there is no per-session mechanism, so while at
// least one cc-engine agy session is open, ~/.gemini/config/mcp_config.json
// carries one extra "cc-engine" MCP server. See agy.md for the findings.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/patyhank/cc-engine/internal/fsshare"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

const agyEntryName = "cc-engine"

var agyMu sync.Mutex // serializes in-process; the lock file covers other processes

type agyJournal struct {
	ConfigPath string        `json:"configPath"`
	BackupFile string        `json:"backupFile"`
	Existed    bool          `json:"existed"`    // mcp_config.json existed before we touched it
	Entry      string        `json:"entry"`      // compact JSON of the injected server entry
	WrittenSHA string        `json:"writtenSha"` // sha256 of the bytes we last wrote
	Sessions   []agySessions `json:"sessions"`
}

type agySessions struct {
	ID  model.ID `json:"id"`
	PID int      `json:"pid"`
}

func agyConfigPath() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".gemini", "config", "mcp_config.json"), nil
}

func agyJournalPath() string { return filepath.Join(paths.Home(), "run", "agy-overlay.json") }

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return true // FindProcess opens the process on Windows and fails when it is gone
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// lockAgy takes the cross-process lock file (stale after 30s).
func lockAgy() (func(), error) {
	dir := filepath.Join(paths.Home(), "run")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	p := filepath.Join(dir, "agy-overlay.lock")
	deadline := time.Now().Add(10 * time.Second)
	for {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			return func() { _ = os.Remove(p) }, nil
		}
		if st, serr := os.Stat(p); serr == nil && time.Since(st.ModTime()) > 30*time.Second {
			_ = os.Remove(p)
			continue
		}
		if time.Now().After(deadline) {
			return nil, errors.New("agy overlay: lock busy")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readJournal() (*agyJournal, error) {
	data, err := os.ReadFile(agyJournalPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var j agyJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

func writeJournal(j *agyJournal) error {
	data, err := marshalJSON(j)
	if err != nil {
		return err
	}
	return atomicWrite(agyJournalPath(), data)
}

func atomicWrite(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".cce-tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// pruneSessions drops sessions whose owning process is gone.
func (j *agyJournal) prune() {
	live := j.Sessions[:0]
	for _, s := range j.Sessions {
		if pidAlive(s.PID) {
			live = append(live, s)
		}
	}
	j.Sessions = live
}

// parseServers splits the config into its top-level keys and mcpServers.
func parseServers(data []byte) (top, servers map[string]json.RawMessage, err error) {
	top = map[string]json.RawMessage{}
	servers = map[string]json.RawMessage{}
	if len(bytes.TrimSpace(data)) == 0 {
		return top, servers, nil
	}
	if err = json.Unmarshal(data, &top); err != nil {
		return nil, nil, err
	}
	if raw, ok := top["mcpServers"]; ok && string(bytes.TrimSpace(raw)) != "null" {
		if err = json.Unmarshal(raw, &servers); err != nil {
			return nil, nil, err
		}
	}
	return top, servers, nil
}

func renderServers(top, servers map[string]json.RawMessage) ([]byte, error) {
	raw, err := json.Marshal(servers)
	if err != nil {
		return nil, err
	}
	top["mcpServers"] = raw
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func compact(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

// AcquireAgy registers session as a user of the agy MCP overlay, injecting the
// cc-engine entry when it is the first. The returned warning is non-empty when
// injection was skipped or degraded (the session still runs, without MCP).
func AcquireAgy(session model.ID, relayExe string) (warning string, err error) {
	agyMu.Lock()
	defer agyMu.Unlock()
	unlock, err := lockAgy()
	if err != nil {
		return "", err
	}
	defer unlock()

	j, err := readJournal()
	if err != nil {
		return "", fmt.Errorf("agy overlay journal: %w", err)
	}
	if j != nil {
		j.prune()
	}
	if j != nil && len(j.Sessions) == 0 {
		// Stale journal from a crashed run: restore before starting over.
		warning, _ = restoreLocked(j)
		j = nil
	}
	if j != nil {
		j.Sessions = append(j.Sessions, agySessions{session, os.Getpid()})
		return "", writeJournal(j)
	}

	cfg, err := agyConfigPath()
	if err != nil {
		return "", err
	}
	data, rerr := fsshare.ReadFile(cfg)
	existed := rerr == nil
	if rerr != nil && !os.IsNotExist(rerr) {
		return "", rerr
	}
	top, servers, perr := parseServers(data)
	if perr != nil {
		return warning + "agy mcp_config.json is not valid JSON; cc-engine MCP not injected", nil
	}
	if _, dup := servers[agyEntryName]; dup {
		return warning + "agy mcp_config.json already has a \"" + agyEntryName + "\" server; left untouched", nil
	}
	entry, _ := json.Marshal(map[string]any{"command": relayExe, "args": []string{"mcp"}})
	servers[agyEntryName] = entry
	out, err := renderServers(top, servers)
	if err != nil {
		return "", err
	}
	bdir := filepath.Join(paths.Home(), "backup", "agy", time.Now().Format("20060102-150405.000"))
	bfile := ""
	if existed {
		bfile = filepath.Join(bdir, "mcp_config.json")
		if err := atomicWrite(bfile, data); err != nil {
			return "", err
		}
	}
	nj := &agyJournal{ConfigPath: cfg, BackupFile: bfile, Existed: existed, Entry: compact(entry), WrittenSHA: sum(out),
		Sessions: []agySessions{{session, os.Getpid()}}}
	if err := writeJournal(nj); err != nil { // journal first: a crash after the write is recoverable
		return "", err
	}
	if err := atomicWrite(cfg, out); err != nil {
		_ = os.Remove(agyJournalPath())
		return "", err
	}
	return warning, nil
}

// ReleaseAgy drops session; the last one restores the config.
func ReleaseAgy(session model.ID) (warning string, err error) {
	agyMu.Lock()
	defer agyMu.Unlock()
	unlock, err := lockAgy()
	if err != nil {
		return "", err
	}
	defer unlock()
	j, err := readJournal()
	if err != nil || j == nil {
		return "", err
	}
	kept := j.Sessions[:0]
	for _, s := range j.Sessions {
		if s.ID != session {
			kept = append(kept, s)
		}
	}
	j.Sessions = kept
	j.prune()
	if len(j.Sessions) > 0 {
		return "", writeJournal(j)
	}
	return restoreLocked(j)
}

// RecoverAgy restores a config left modified by a crashed run. Call at GUI
// startup; it does nothing while live sessions still hold the overlay.
func RecoverAgy() (warning string, err error) {
	agyMu.Lock()
	defer agyMu.Unlock()
	unlock, err := lockAgy()
	if err != nil {
		return "", err
	}
	defer unlock()
	j, err := readJournal()
	if err != nil || j == nil {
		return "", err
	}
	j.prune()
	if len(j.Sessions) > 0 {
		return "", writeJournal(j)
	}
	return restoreLocked(j)
}

// restoreLocked undoes the injection and deletes the journal (caller holds the lock).
func restoreLocked(j *agyJournal) (string, error) {
	defer os.Remove(agyJournalPath())
	data, err := fsshare.ReadFile(j.ConfigPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if sum(data) == j.WrittenSHA { // untouched since we wrote it: byte-exact restore
		if !j.Existed {
			return "", os.Remove(j.ConfigPath)
		}
		orig, err := os.ReadFile(j.BackupFile)
		if err != nil {
			return "agy config left as is (backup unreadable): " + j.BackupFile, nil
		}
		return "", atomicWrite(j.ConfigPath, orig)
	}
	manual := " (backup: " + j.BackupFile + ")"
	top, servers, perr := parseServers(data)
	if perr != nil {
		return "agy mcp_config.json changed and is not valid JSON; cc-engine entry not removed" + manual, nil
	}
	cur, ok := servers[agyEntryName]
	if !ok {
		return "", nil
	}
	if compact(cur) != j.Entry {
		return "agy \"cc-engine\" MCP entry was edited meanwhile; left in place" + manual, nil
	}
	delete(servers, agyEntryName)
	if !j.Existed && len(servers) == 0 && len(top) == 1 {
		return "", os.Remove(j.ConfigPath)
	}
	out, err := renderServers(top, servers)
	if err != nil {
		return "", err
	}
	return "", atomicWrite(j.ConfigPath, out)
}
