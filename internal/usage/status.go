package usage

import (
	"fmt"
	"math"
	"time"
)

// Glyphs are quarter-fill pies, from empty to full.
var glyphs = []string{"○", "◔", "◑", "◕", "●"}

// PieGlyph returns the pie glyph for a used percentage.
func PieGlyph(pct float64) string {
	i := int(math.Floor((pct + 12.5) / 25))
	if i < 0 {
		i = 0
	}
	if i >= len(glyphs) {
		i = len(glyphs) - 1
	}
	return glyphs[i]
}

// StatusText is the compact meter for the native status bar, e.g.
//
//	"◕ claude 62% · 1h12m left"   (the limit runs out before it resets)
//	"◔ codex 31% · ↻2h05m"        (it resets first; countdown to reset)
//	"◔ claude 4.2M tok"           (no limit info: today's tokens)
//
// It reports the most used limit across all agents (the binding constraint).
// An empty snapshot yields "".
func StatusText(s Snapshot) string {
	var best *Limit
	var bestAgent string
	for i := range s.Agents {
		for j := range s.Agents[i].Limits {
			l := &s.Agents[i].Limits[j]
			if best == nil || l.UsedPct > best.UsedPct {
				best, bestAgent = l, string(s.Agents[i].Agent)
			}
		}
	}
	if best == nil {
		for _, a := range s.Agents {
			if a.TokensToday > 0 {
				return fmt.Sprintf("%s %s %s tok", PieGlyph(0), a.Agent, FormatTokens(a.TokensToday))
			}
		}
		return ""
	}
	out := fmt.Sprintf("%s %s %d%%", PieGlyph(best.UsedPct), bestAgent, int(math.Round(best.UsedPct)))
	switch {
	case best.UsedPct >= 100:
		if best.ResetsInSec > 0 {
			out += " · ↻" + FormatDuration(time.Duration(best.ResetsInSec)*time.Second)
		}
	case best.ExhaustsBeforeReset && best.EstTimeToLimitSec > 0:
		out += " · " + FormatDuration(time.Duration(best.EstTimeToLimitSec)*time.Second) + " left"
	case best.ResetsInSec > 0:
		out += " · ↻" + FormatDuration(time.Duration(best.ResetsInSec)*time.Second)
	}
	return out
}

// StatusSeverity is the color class ("ok", "warn", "err", "" when empty) for
// the status bar text.
func StatusSeverity(s Snapshot) string {
	max, any := 0.0, false
	for _, a := range s.Agents {
		for _, l := range a.Limits {
			any = true
			max = math.Max(max, l.UsedPct)
		}
	}
	if !any {
		return ""
	}
	return Severity(max)
}

// FormatTokens renders 950, 12.3k, 4.2M.
func FormatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}
