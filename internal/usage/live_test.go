package usage

import (
	"os"
	"testing"
	"time"
)

// TestLiveSources reads the real local agent data (read-only) and logs only
// counts. Needs CCE_LIVE=1.
func TestLiveSources(t *testing.T) {
	if os.Getenv("CCE_LIVE") != "1" {
		t.Skip("CCE_LIVE=1 to read real agent data")
	}
	src := DefaultSources()
	now := time.Now()
	if tot, err := ScanClaude(src.ClaudeProjects, now); err != nil {
		t.Logf("claude: %v", err)
	} else {
		t.Logf("claude: today=%d io=%d lastHour=%d block=%v", tot.TokensToday, tot.TokensTodayIO, tot.TokensLastHour, tot.Block != nil)
	}
	if sm, tot, err := ReadCodex(src.CodexSessions, now); err != nil {
		t.Logf("codex: %v", err)
	} else {
		t.Logf("codex: limits=%d today=%d", len(sm.Limits), tot.TokensToday)
	}
	if tot, err := ReadOpenCode(src.OpenCodeDB, now); err != nil {
		t.Logf("opencode: %v", err)
	} else {
		t.Logf("opencode: today=%d io=%d", tot.TokensToday, tot.TokensTodayIO)
	}
}
