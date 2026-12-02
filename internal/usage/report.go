package usage

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Report is what a statusline relay sends to the GUI (IPC method "usage") or
// appends to the usage log when the GUI is down.
type Report struct {
	Agent   string          `json:"agent"`
	Session string          `json:"session,omitempty"`
	Time    time.Time       `json:"time"`
	Payload json.RawMessage `json:"payload"` // the agent's raw statusline JSON
}

// LogPath is the fallback file written while the GUI is not running.
func LogPath() string { return filepath.Join(paths.Home(), "usage.jsonl") }

// AppendLog appends one report to LogPath (a single write keeps lines whole).
// The file is bounded: when it grows past 1 MiB it is truncated first.
func AppendLog(r Report) error {
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	p := LogPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if st, err := os.Stat(p); err == nil && st.Size() > 1<<20 {
		_ = os.Truncate(p, 0)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

// Ingest parses a report and feeds the tracker. Unknown agents are ignored
// (only claude has a statusline payload today).
func (t *Tracker) Ingest(r Report) error {
	switch model.AgentID(r.Agent) {
	case model.AgentClaude:
		ts := r.Time
		if ts.IsZero() {
			ts = t.opt.Now()
		}
		sm, err := ParseClaudeStatusline(r.Payload, ts)
		if err != nil {
			return err
		}
		if sm.Session == "" {
			sm.Session = r.Session
		}
		t.Observe(sm)
		return nil
	}
	return fmt.Errorf("usage: no statusline reader for agent %q", r.Agent)
}

// ReplayLog ingests the reports stored in LogPath() while the GUI was down
// (oldest first) and empties the file. Only the newest 500 lines are used.
func (t *Tracker) ReplayLog() {
	p := LogPath()
	f, err := os.Open(p)
	if err != nil {
		return
	}
	var rs []Report
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for sc.Scan() {
		var r Report
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Agent != "" {
			rs = append(rs, r)
		}
	}
	_ = f.Close()
	_ = os.Truncate(p, 0)
	if len(rs) > 500 {
		rs = rs[len(rs)-500:]
	}
	for _, r := range rs {
		_ = t.Ingest(r)
	}
}
