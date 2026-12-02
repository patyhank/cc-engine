package usage

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/patyhank/cc-engine/internal/fsshare"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ------------------------------------------------------------ statusline

// ParseClaudeStatusline decodes the JSON Claude Code feeds to a statusLine
// command. Fields are read defensively (types vary between versions):
//
//	rate_limits.five_hour / seven_day { used_percentage, resets_at }
//	cost.total_cost_usd, model.display_name|id, session_id,
//	context_window.used_percentage
//
// rate_limits is absent until the first API response of a session (and for
// API-key users); that is not an error: Sample.Limits is then empty.
func ParseClaudeStatusline(raw []byte, now time.Time) (Sample, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return Sample{}, fmt.Errorf("usage: statusline json: %w", err)
	}
	sm := Sample{Agent: model.AgentClaude, Time: now, ContextPct: -1, Source: "statusline"}
	sm.Session = str(m["session_id"])
	switch v := m["model"].(type) {
	case string:
		sm.Model = v
	case map[string]any:
		sm.Model = firstNonEmpty(str(v["display_name"]), str(v["id"]))
	}
	if c, ok := m["cost"].(map[string]any); ok {
		sm.CostUSD, _ = num(c["total_cost_usd"])
	}
	if c, ok := m["context_window"].(map[string]any); ok {
		if p, ok := num(c["used_percentage"]); ok {
			sm.ContextPct = clampPct(p)
		}
	}
	if rl, ok := m["rate_limits"].(map[string]any); ok {
		for _, w := range []struct {
			key, name string
			minutes   int
		}{{"five_hour", Window5h, 300}, {"seven_day", Window7d, 10080}} {
			o, ok := rl[w.key].(map[string]any)
			if !ok {
				continue
			}
			p, ok := num(o["used_percentage"])
			if !ok {
				if p, ok = num(o["utilization"]); !ok {
					continue
				}
			}
			l := Limit{Window: w.name, WindowMinutes: w.minutes, UsedPct: clampPct(p), UpdatedAt: now}
			l.ResetsAt = parseResetsAt(o["resets_at"])
			sm.Limits = append(sm.Limits, l)
		}
	}
	return sm, nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// num converts JSON numbers and numeric strings.
func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

func clampPct(p float64) float64 { return math.Max(0, math.Min(100, p)) }

// parseResetsAt accepts epoch seconds, epoch milliseconds, numeric strings
// and RFC 3339 strings. Unknown input yields the zero time.
func parseResetsAt(v any) time.Time {
	if s, ok := v.(string); ok {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t
		}
	}
	f, ok := num(v)
	if !ok || f <= 0 {
		return time.Time{}
	}
	if f > 1e11 { // milliseconds
		return time.UnixMilli(int64(f))
	}
	return time.Unix(int64(f), 0)
}

// FormatStatusLine renders the short text the statusline relay prints, e.g.
// "Opus 4.7 | 5h 62% ↻1h12m | 7d 30% ↻4d | ctx 40%".
func FormatStatusLine(sm Sample, now time.Time) string {
	var parts []string
	if sm.Model != "" {
		parts = append(parts, sm.Model)
	}
	for _, l := range sm.Limits {
		s := fmt.Sprintf("%s %d%%", l.Window, int(math.Round(l.UsedPct)))
		if !l.ResetsAt.IsZero() && l.ResetsAt.After(now) {
			s += " ↻" + FormatDuration(l.ResetsAt.Sub(now))
		}
		parts = append(parts, s)
	}
	if sm.ContextPct >= 0 {
		parts = append(parts, fmt.Sprintf("ctx %d%%", int(math.Round(sm.ContextPct))))
	}
	return strings.Join(parts, " | ")
}

// FormatDuration renders "<1m", "42m", "1h12m", "2d3h".
func FormatDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	}
	return fmt.Sprintf("%dd%dh", int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour))
}

// -------------------------------------------------------- transcript scan

type tokenEntry struct {
	t              time.Time
	in, out        int64
	cacheW, cacheR int64
	cost           float64
}

func (e tokenEntry) all() int64 { return e.in + e.out + e.cacheW + e.cacheR }

// ScanClaude reads ~/.claude/projects/**.jsonl (read-only, only files touched
// in the last 48h) and returns today's totals and the active 5-hour block
// (ccusage style: a block starts at the first message rounded down to the
// hour and lasts 5 hours; a gap of 5 hours starts a new one).
func ScanClaude(root string, now time.Time) (Totals, error) {
	var entries []tokenEntry
	seen := map[string]bool{}
	cutoff := now.Add(-48 * time.Hour)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		if info, err := d.Info(); err != nil || info.ModTime().Before(cutoff) {
			return nil
		}
		f, err := fsshare.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 256<<10), 64<<20)
		for sc.Scan() {
			if e, key, ok := parseClaudeUsageLine(sc.Bytes()); ok && e.t.After(cutoff) {
				if key != "" {
					if seen[key] {
						continue
					}
					seen[key] = true
				}
				entries = append(entries, e)
			}
		}
		return nil
	})
	if err != nil && len(entries) == 0 {
		return Totals{}, err
	}
	return totalsFromEntries(entries, now), nil
}

var usageMarker = []byte(`"usage"`)

func parseClaudeUsageLine(line []byte) (tokenEntry, string, bool) {
	if !containsBytes(line, usageMarker) {
		return tokenEntry{}, "", false
	}
	var l struct {
		Type      string  `json:"type"`
		Timestamp string  `json:"timestamp"`
		RequestID string  `json:"requestId"`
		CostUSD   float64 `json:"costUSD"`
		Message   struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Usage *struct {
				In     int64 `json:"input_tokens"`
				Out    int64 `json:"output_tokens"`
				CacheW int64 `json:"cache_creation_input_tokens"`
				CacheR int64 `json:"cache_read_input_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &l) != nil || l.Message.Usage == nil {
		return tokenEntry{}, "", false
	}
	ts, err := time.Parse(time.RFC3339, l.Timestamp)
	if err != nil {
		return tokenEntry{}, "", false
	}
	u := l.Message.Usage
	e := tokenEntry{t: ts, in: u.In, out: u.Out, cacheW: u.CacheW, cacheR: u.CacheR}
	e.cost = l.CostUSD
	if e.cost == 0 {
		e.cost = EstimateCost(l.Message.Model, e)
	}
	key := ""
	if l.Message.ID != "" && l.RequestID != "" {
		key = l.Message.ID + ":" + l.RequestID
	}
	return e, key, e.all() > 0
}

func containsBytes(b, sub []byte) bool { return strings.Contains(string(b), string(sub)) }

// price is USD per million tokens.
type price struct{ in, out, cacheW, cacheR float64 }

var (
	opusNew = regexp.MustCompile(`opus-(4-[5-9]|[5-9])`)
	// Pricing is an estimate and easy to tune here.
	priceOpusLegacy = price{15, 75, 18.75, 1.5}
	priceOpus       = price{5, 25, 6.25, 0.5}
	priceSonnet     = price{3, 15, 3.75, 0.3}
	priceHaiku      = price{1, 5, 1.25, 0.1}
)

// EstimateCost estimates the USD cost of one entry from the model family.
func EstimateCost(modelName string, e tokenEntry) float64 {
	m := strings.ToLower(modelName)
	var p price
	switch {
	case strings.Contains(m, "opus"):
		p = priceOpusLegacy
		if opusNew.MatchString(m) {
			p = priceOpus
		}
	case strings.Contains(m, "haiku"):
		p = priceHaiku
	case strings.Contains(m, "sonnet"), strings.Contains(m, "claude"):
		p = priceSonnet
	default:
		return 0
	}
	return (float64(e.in)*p.in + float64(e.out)*p.out + float64(e.cacheW)*p.cacheW + float64(e.cacheR)*p.cacheR) / 1e6
}

func totalsFromEntries(entries []tokenEntry, now time.Time) Totals {
	sort.Slice(entries, func(i, j int) bool { return entries[i].t.Before(entries[j].t) })
	y, mo, d := now.Date()
	dayStart := time.Date(y, mo, d, 0, 0, 0, 0, now.Location())
	tot := Totals{CostIsEstimated: true}
	var blk *Block
	var last time.Time
	for _, e := range entries {
		if !e.t.Before(dayStart) {
			tot.TokensToday += e.all()
			tot.TokensTodayIO += e.in + e.out
			tot.CostToday += e.cost
		}
		if now.Sub(e.t) <= time.Hour && !e.t.After(now) {
			tot.TokensLastHour += e.in + e.out
		}
		if blk == nil || !e.t.Before(blk.End) || e.t.Sub(last) >= 5*time.Hour {
			start := e.t.UTC().Truncate(time.Hour)
			blk = &Block{Start: start, End: start.Add(5 * time.Hour)}
		}
		blk.Tokens += e.all()
		blk.CostUSD += e.cost
		last = e.t
	}
	if blk != nil && blk.End.After(now) && now.Sub(last) < 5*time.Hour {
		tot.Block = blk
	}
	return tot
}
