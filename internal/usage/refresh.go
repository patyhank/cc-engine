package usage

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

// Sources are the read-only locations Refresh scans. Empty = skipped.
type Sources struct {
	ClaudeProjects string // ~/.claude/projects
	CodexSessions  string // ~/.codex/sessions
	OpenCodeDB     string // opencode.db
}

// DefaultSources returns the standard locations under the user's home.
func DefaultSources() Sources {
	h, err := os.UserHomeDir()
	if err != nil {
		return Sources{}
	}
	return Sources{
		ClaudeProjects: filepath.Join(h, ".claude", "projects"),
		CodexSessions:  filepath.Join(h, ".codex", "sessions"),
		OpenCodeDB:     DefaultOpenCodeDB(),
	}
}

// Refresh re-reads the transcript-based sources (token totals, codex limits,
// the claude fallback block). It is throttled to Options.RefreshEvery unless
// force is set, and best effort: missing sources are silently skipped.
func (t *Tracker) Refresh(ctx context.Context, force bool) {
	now := t.opt.Now()
	t.mu.Lock()
	if !force && now.Sub(t.lastRefresh) < t.opt.RefreshEvery {
		t.mu.Unlock()
		return
	}
	t.lastRefresh = now
	t.mu.Unlock()
	src := t.opt.Sources
	if src.ClaudeProjects != "" && ctx.Err() == nil {
		if tot, err := ScanClaude(src.ClaudeProjects, now); err == nil {
			t.SetTotals(model.AgentClaude, tot)
		}
	}
	if src.CodexSessions != "" && ctx.Err() == nil {
		if sm, tot, err := ReadCodex(src.CodexSessions, now); err == nil {
			t.SetTotals(model.AgentCodex, tot)
			t.Observe(sm)
		}
	}
	if src.OpenCodeDB != "" && ctx.Err() == nil {
		if tot, err := ReadOpenCode(src.OpenCodeDB, now); err == nil {
			t.SetTotals(model.AgentOpenCode, tot)
		}
	}
}

// Run refreshes every interval until ctx ends (optional; Snapshot callers
// can also just call Refresh(ctx, false) on demand).
func (t *Tracker) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	t.Refresh(ctx, true)
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			t.Refresh(ctx, true)
		}
	}
}
