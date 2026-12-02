package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/patyhank/cc-engine/internal/fsshare"
	"github.com/patyhank/cc-engine/pkg/model"
)

// CodexReading is what one rollout file says about quota and tokens.
type CodexReading struct {
	Time        time.Time // timestamp of the token_count event
	Limits      []Limit
	TotalTokens int64 // total_token_usage.total_tokens of that session so far
}

// ParseCodexLine decodes one rollout JSONL line. ok is false unless it is an
// event_msg/token_count carrying info or rate_limits. Handles primary and
// secondary windows with resets_at (epoch) or resets_in_seconds.
func ParseCodexLine(line []byte, now time.Time) (CodexReading, bool) {
	if !bytes.Contains(line, []byte("token_count")) {
		return CodexReading{}, false
	}
	var l struct {
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Type string `json:"type"`
			Info *struct {
				Total struct {
					Total int64 `json:"total_tokens"`
				} `json:"total_token_usage"`
			} `json:"info"`
			RateLimits map[string]json.RawMessage `json:"rate_limits"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &l) != nil || l.Payload.Type != "token_count" {
		return CodexReading{}, false
	}
	r := CodexReading{Time: now}
	if t, err := time.Parse(time.RFC3339, l.Timestamp); err == nil {
		r.Time = t
	}
	if l.Payload.Info != nil {
		r.TotalTokens = l.Payload.Info.Total.Total
	}
	for _, key := range []string{"primary", "secondary"} {
		raw := l.Payload.RateLimits[key]
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var w struct {
			UsedPercent   *float64 `json:"used_percent"`
			WindowMinutes int      `json:"window_minutes"`
			ResetsAt      any      `json:"resets_at"`
			ResetsIn      *float64 `json:"resets_in_seconds"`
			ResetsAfter   *float64 `json:"resets_after_seconds"`
		}
		if json.Unmarshal(raw, &w) != nil || w.UsedPercent == nil {
			continue
		}
		lim := Limit{Window: windowName(w.WindowMinutes, key), WindowMinutes: w.WindowMinutes, UsedPct: clampPct(*w.UsedPercent), UpdatedAt: r.Time}
		lim.ResetsAt = parseResetsAt(w.ResetsAt)
		for _, rel := range []*float64{w.ResetsIn, w.ResetsAfter} {
			if lim.ResetsAt.IsZero() && rel != nil {
				lim.ResetsAt = r.Time.Add(time.Duration(*rel * float64(time.Second)))
			}
		}
		r.Limits = append(r.Limits, lim)
	}
	if len(r.Limits) == 0 && r.TotalTokens == 0 {
		return CodexReading{}, false
	}
	return r, true
}

func windowName(minutes int, fallback string) string {
	switch {
	case minutes == 300:
		return Window5h
	case minutes == 10080:
		return Window7d
	case minutes > 0 && minutes%1440 == 0:
		return fmt.Sprintf("%dd", minutes/1440)
	case minutes > 0 && minutes%60 == 0:
		return fmt.Sprintf("%dh", minutes/60)
	case minutes > 0:
		return fmt.Sprintf("%dm", minutes)
	}
	return fallback
}

const codexTail = 512 << 10

// lastCodexReading scans the tail of one rollout file and returns its newest
// reading that has rate limits (limits) and the newest token total.
func lastCodexReading(path string, now time.Time) (CodexReading, bool) {
	f, err := fsshare.Open(path)
	if err != nil {
		return CodexReading{}, false
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > codexTail {
		_, _ = f.Seek(st.Size()-codexTail, io.SeekStart)
	}
	var best CodexReading
	found := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 256<<10), 32<<20)
	for sc.Scan() {
		r, ok := ParseCodexLine(sc.Bytes(), now)
		if !ok {
			continue
		}
		if r.TotalTokens == 0 {
			r.TotalTokens = best.TotalTokens
		}
		if len(r.Limits) == 0 {
			r.Limits = best.Limits
		}
		best, found = r, true
	}
	return best, found
}

// ReadCodex inspects uncompressed rollout files (*.jsonl) under root that
// changed in the last 48h. It returns the newest rate limits seen anywhere,
// and today's token total (sum of each today-active session's running
// total). Compressed archives (.zst) are ignored.
func ReadCodex(root string, now time.Time) (sm Sample, tot Totals, err error) {
	type cand struct {
		path string
		mod  time.Time
	}
	var files []cand
	cutoff := now.Add(-48 * time.Hour)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(p, ".jsonl") || !strings.HasPrefix(d.Name(), "rollout-") {
			return nil
		}
		if info, err := d.Info(); err == nil && info.ModTime().After(cutoff) {
			files = append(files, cand{p, info.ModTime()})
		}
		return nil
	})
	sm = Sample{Agent: model.AgentCodex, Time: now, ContextPct: -1, Source: "codex"}
	if len(files) == 0 {
		return sm, tot, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	y, mo, d := now.Date()
	dayStart := time.Date(y, mo, d, 0, 0, 0, 0, now.Location())
	var newest time.Time
	for _, c := range files {
		r, ok := lastCodexReading(c.path, now)
		if !ok {
			continue
		}
		if !c.mod.Before(dayStart) {
			tot.TokensToday += r.TotalTokens
		}
		if len(r.Limits) > 0 && r.Time.After(newest) {
			newest, sm.Limits, sm.Time = r.Time, r.Limits, r.Time
		}
	}
	return sm, tot, nil
}
