package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

var t0 = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func TestParseClaudeStatusline(t *testing.T) {
	reset5 := t0.Add(72 * time.Minute).Unix()
	raw := []byte(`{"session_id":"abc","model":{"id":"claude-opus","display_name":"Opus"},
	"cost":{"total_cost_usd":1.25},"context_window":{"used_percentage":40.5},
	"rate_limits":{"five_hour":{"used_percentage":62.4,"resets_at":` + itoa(reset5) + `},
	"seven_day":{"used_percentage":"30","resets_at":"2026-12-05T12:00:00Z"}}}`)
	sm, err := ParseClaudeStatusline(raw, t0)
	if err != nil {
		t.Fatal(err)
	}
	if sm.Session != "abc" || sm.Model != "Opus" || sm.CostUSD != 1.25 || sm.ContextPct != 40.5 || len(sm.Limits) != 2 {
		t.Fatalf("%+v", sm)
	}
	if l := sm.Limits[0]; l.Window != "5h" || l.UsedPct != 62.4 || !l.ResetsAt.Equal(time.Unix(reset5, 0)) || l.WindowMinutes != 300 {
		t.Fatalf("5h: %+v", l)
	}
	if l := sm.Limits[1]; l.Window != "7d" || l.UsedPct != 30 || !l.ResetsAt.Equal(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("7d: %+v", l)
	}
	txt := FormatStatusLine(sm, t0)
	if !strings.Contains(txt, "5h 62%") || !strings.Contains(txt, "↻1h12m") || !strings.Contains(txt, "ctx 41%") {
		t.Fatalf("text %q", txt)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestParseClaudeStatuslineDefensive(t *testing.T) {
	// No rate_limits (API key user / first turn), model as plain string, ms epoch, clamped percent.
	sm, err := ParseClaudeStatusline([]byte(`{"model":"sonnet","rate_limits":{"five_hour":{"used_percentage":140,"resets_at":1790000000000},"seven_day":{"bogus":1},"weird":3}}`), t0)
	if err != nil || sm.Model != "sonnet" || len(sm.Limits) != 1 || sm.Limits[0].UsedPct != 100 || sm.Limits[0].ResetsAt.UnixMilli() != 1790000000000 {
		t.Fatalf("%+v %v", sm, err)
	}
	sm, err = ParseClaudeStatusline([]byte(`{}`), t0)
	if err != nil || len(sm.Limits) != 0 || sm.ContextPct != -1 {
		t.Fatalf("%+v %v", sm, err)
	}
	if _, err := ParseClaudeStatusline([]byte(`not json`), t0); err == nil {
		t.Fatal("want error")
	}
}

func TestParseCodexLine(t *testing.T) {
	line := `{"timestamp":"2026-12-02T11:50:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":5086618}},"rate_limits":{"primary":{"used_percent":78.0,"window_minutes":300,"resets_at":1796212800},"secondary":{"used_percent":10,"window_minutes":10080,"resets_in_seconds":3600},"credits":{}}}}`
	r, ok := ParseCodexLine([]byte(line), t0)
	if !ok || r.TotalTokens != 5086618 || len(r.Limits) != 2 {
		t.Fatalf("%+v %v", r, ok)
	}
	if l := r.Limits[0]; l.Window != "5h" || l.UsedPct != 78 || l.ResetsAt.Unix() != 1796212800 {
		t.Fatalf("%+v", l)
	}
	if l := r.Limits[1]; l.Window != "7d" || !l.ResetsAt.Equal(r.Time.Add(time.Hour)) {
		t.Fatalf("%+v", l)
	}
	// rate_limits null, other event types, junk
	if r, ok := ParseCodexLine([]byte(`{"payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":9}},"rate_limits":null}}`), t0); !ok || len(r.Limits) != 0 || r.TotalTokens != 9 {
		t.Fatalf("%+v %v", r, ok)
	}
	for _, bad := range []string{`{"payload":{"type":"agent_message"}}`, "garbage token_count", `{"payload":{"type":"token_count"}}`} {
		if _, ok := ParseCodexLine([]byte(bad), t0); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if windowName(1440, "x") != "1d" || windowName(120, "x") != "2h" || windowName(45, "x") != "45m" || windowName(0, "primary") != "primary" {
		t.Error("windowName")
	}
}

func TestReadCodex(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "2026", "12", "02")
	_ = os.MkdirAll(dir, 0o755)
	tc := func(ts string, total int, pct float64, resets int64) string {
		return `{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":` + itoa(int64(total)) + `}},"rate_limits":{"primary":{"used_percent":` + string(mustJSON(pct)) + `,"window_minutes":300,"resets_at":` + itoa(resets) + `}}}}`
	}
	reset := t0.Add(2 * time.Hour).Unix()
	body := "{\"type\":\"session_meta\"}\n" + tc("2026-12-02T10:00:00Z", 100, 10, reset) + "\n" + tc("2026-12-02T11:00:00Z", 500, 25, reset) + "\n"
	_ = os.WriteFile(filepath.Join(dir, "rollout-a.jsonl"), []byte(body), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "rollout-b.jsonl"), []byte(tc("2026-12-02T09:00:00Z", 300, 5, reset)+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "rollout-c.jsonl.zst"), []byte("zst"), 0o644) // ignored
	now := time.Now()
	sm, tot, err := ReadCodex(root, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(sm.Limits) != 1 || sm.Limits[0].UsedPct != 25 || tot.TokensToday != 800 {
		t.Fatalf("%+v %+v", sm, tot)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestScanClaude(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "proj"), 0o755)
	now := time.Now()
	ent := func(at time.Time, id string, in, out, cw, cr int) string {
		return `{"type":"assistant","timestamp":"` + at.UTC().Format(time.RFC3339) + `","requestId":"r` + id + `","message":{"id":"m` + id + `","model":"claude-sonnet-4-5","usage":{"input_tokens":` + itoa(int64(in)) + `,"output_tokens":` + itoa(int64(out)) + `,"cache_creation_input_tokens":` + itoa(int64(cw)) + `,"cache_read_input_tokens":` + itoa(int64(cr)) + `}}}`
	}
	lines := []string{
		ent(now.Add(-30*time.Minute), "1", 100, 50, 1000, 2000),
		ent(now.Add(-30*time.Minute), "1", 100, 50, 1000, 2000), // duplicate, must be ignored
		ent(now.Add(-10*time.Minute), "2", 10, 20, 0, 0),
		`{"type":"user","message":{"content":"hi"}}`,
		`{"type":"assistant","message":{"usage":{"input_tokens":1}}}`, // no timestamp
	}
	_ = os.WriteFile(filepath.Join(root, "proj", "s.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	tot, err := ScanClaude(root, now)
	if err != nil {
		t.Fatal(err)
	}
	if tot.TokensLastHour != 180 || tot.Block == nil || tot.Block.Tokens != 3180 || !tot.Block.End.After(now) || tot.CostToday <= 0 {
		t.Fatalf("%+v block=%+v", tot, tot.Block)
	}
	// Today's tokens only count entries since local midnight (all fall into today unless it is just past midnight).
	y, m, d := now.Date()
	if !now.Add(-30*time.Minute).Before(time.Date(y, m, d, 0, 0, 0, 0, now.Location())) && tot.TokensToday != 3180 {
		t.Fatalf("today %d", tot.TokensToday)
	}
}

func TestBlocksAndGaps(t *testing.T) {
	// Entries 6h apart form separate blocks; an old block is not active.
	es := []tokenEntry{{t: t0.Add(-9 * time.Hour), in: 10}, {t: t0.Add(-8 * time.Hour), in: 10}, {t: t0.Add(-1 * time.Hour), in: 5}}
	tot := totalsFromEntries(es, t0)
	if tot.Block == nil || tot.Block.Tokens != 5 {
		t.Fatalf("%+v", tot.Block)
	}
	if got := totalsFromEntries(es[:2], t0); got.Block != nil {
		t.Fatalf("expired block active: %+v", got.Block)
	}
}

func TestEstimateCost(t *testing.T) {
	e := tokenEntry{in: 1_000_000, out: 1_000_000}
	if c := EstimateCost("claude-sonnet-4-5", e); c != 18 {
		t.Errorf("sonnet %v", c)
	}
	if c := EstimateCost("claude-opus-4-1", e); c != 90 {
		t.Errorf("opus legacy %v", c)
	}
	if c := EstimateCost("claude-opus-4-7", e); c != 30 {
		t.Errorf("opus new %v", c)
	}
	if EstimateCost("gpt-x", e) != 0 {
		t.Error("unknown model must be 0")
	}
}

func TestBurnRate(t *testing.T) {
	win := Limit{Window: Window5h, WindowMinutes: 300, UsedPct: 50, ResetsAt: t0.Add(2 * time.Hour)}
	// Window average: 50% in the 3h elapsed -> 16.67%/h.
	if b := burnPctPerHour(nil, win, t0); b < 16.6 || b > 16.7 {
		t.Fatalf("avg %v", b)
	}
	// Recent slope: 10% over 30 minutes -> 20%/h (wins over the average).
	hist := []point{{t0.Add(-30 * time.Minute), 40}, {t0, 50}}
	if b := burnPctPerHour(hist, win, t0); b < 19.9 || b > 20.1 {
		t.Fatalf("slope %v", b)
	}
	// Too little history and window just started: unknown.
	fresh := Limit{Window: Window5h, UsedPct: 3, ResetsAt: t0.Add(299 * time.Minute)}
	if b := burnPctPerHour(nil, fresh, t0); b != 0 {
		t.Fatalf("fresh %v", b)
	}
	// Estimates.
	win.BurnPctPerHour = 20
	sec, before := estimate(win, t0) // 50/20 = 2.5h to limit, 2h to reset: lasts
	if sec != 9000 || before {
		t.Fatalf("lasts until reset: %d %v", sec, before)
	}
	win.BurnPctPerHour = 50 // 1h to limit, 2h to reset
	if sec, before := estimate(win, t0); sec != 3600 || !before {
		t.Fatalf("exhausts: %d %v", sec, before)
	}
	win.UsedPct = 100
	if sec, before := estimate(win, t0); sec != 0 || !before {
		t.Fatalf("full: %d %v", sec, before)
	}
}

type sink struct {
	mu  sync.Mutex
	evs []model.Event
}

func (s *sink) Publish(e model.Event) { s.mu.Lock(); s.evs = append(s.evs, e); s.mu.Unlock() }

func TestTrackerObserveSnapshotEvents(t *testing.T) {
	now := t0
	sk := &sink{}
	tr := NewTracker(Options{Now: func() time.Time { return now }, Publish: sk.Publish, PublishEvery: time.Hour})
	obs := func(pct float64) {
		tr.Observe(Sample{Agent: model.AgentClaude, Time: now, Model: "Opus", Source: "statusline", Limits: []Limit{
			{Window: Window5h, WindowMinutes: 300, UsedPct: pct, ResetsAt: t0.Add(2 * time.Hour)},
			{Window: Window7d, WindowMinutes: 10080, UsedPct: 20, ResetsAt: t0.Add(72 * time.Hour)}}})
	}
	obs(40)
	now = t0.Add(30 * time.Minute)
	obs(55)
	if len(sk.evs) != 2 {
		t.Fatalf("events %d", len(sk.evs))
	}
	obs(55) // unchanged, within PublishEvery: no event
	if len(sk.evs) != 2 {
		t.Fatalf("unchanged sample published: %d", len(sk.evs))
	}
	if sk.evs[0].Kind != model.EvUsage || model.EvUsage != "usage" {
		t.Fatalf("kind %q", sk.evs[0].Kind)
	}
	snap := tr.Snapshot()
	if len(snap.Agents) != 1 || len(snap.Agents[0].Limits) != 2 {
		t.Fatalf("%+v", snap)
	}
	a := snap.Agents[0]
	l := a.Limits[0]
	// 15% in 30 minutes = 30%/h; 45% left -> 1.5h; resets in 1.5h (2h - 30min): borderline equal counts as lasting.
	if l.Window != "5h" || l.BurnPctPerHour < 29 || l.BurnPctPerHour > 31 || l.Severity != "ok" || l.ResetsInSec != 5400 {
		t.Fatalf("%+v", l)
	}
	if a.Model != "Opus" || a.Source != "statusline" {
		t.Fatalf("%+v", a)
	}
	// An older sample is ignored; expired windows disappear.
	tr.Observe(Sample{Agent: model.AgentClaude, Time: t0.Add(-time.Hour), Limits: []Limit{{Window: Window5h, UsedPct: 1, ResetsAt: t0.Add(2 * time.Hour)}}})
	if tr.Snapshot().Agents[0].Limits[0].UsedPct != 55 {
		t.Fatal("stale sample applied")
	}
	now = t0.Add(3 * time.Hour)
	if got := tr.Snapshot().Agents[0].Limits; len(got) != 1 || got[0].Window != "7d" {
		t.Fatalf("expired window kept: %+v", got)
	}
	// Event payload is a Snapshot of just that agent.
	var ev Snapshot
	if err := json.Unmarshal(sk.evs[1].Data, &ev); err != nil || len(ev.Agents) != 1 || ev.Agents[0].Agent != model.AgentClaude {
		t.Fatalf("%v %+v", err, ev)
	}
}

func TestTrackerNewWindowResetsHistory(t *testing.T) {
	now := t0
	tr := NewTracker(Options{Now: func() time.Time { return now }})
	tr.Observe(Sample{Agent: model.AgentCodex, Time: now, Limits: []Limit{{Window: Window5h, WindowMinutes: 300, UsedPct: 90, ResetsAt: now.Add(time.Hour)}}})
	now = now.Add(2 * time.Hour)
	tr.Observe(Sample{Agent: model.AgentCodex, Time: now, Limits: []Limit{{Window: Window5h, WindowMinutes: 300, UsedPct: 2, ResetsAt: now.Add(5 * time.Hour)}}})
	l := tr.Snapshot().Agents[0].Limits[0]
	if l.UsedPct != 2 || l.BurnPctPerHour != 0 || l.ExhaustsBeforeReset {
		t.Fatalf("%+v", l)
	}
}

func TestSetTotalsAndStatusText(t *testing.T) {
	now := t0
	tr := NewTracker(Options{Now: func() time.Time { return now }})
	tr.SetTotals(model.AgentOpenCode, Totals{TokensToday: 1_200_000, TokensTodayIO: 100})
	if got := StatusText(tr.Snapshot()); got != "○ opencode 1.2M tok" {
		t.Fatalf("%q", got)
	}
	tr.Observe(Sample{Agent: model.AgentClaude, Time: now, Limits: []Limit{{Window: Window5h, WindowMinutes: 300, UsedPct: 62, ResetsAt: now.Add(4 * time.Hour)}}})
	tr.Observe(Sample{Agent: model.AgentCodex, Time: now, Limits: []Limit{{Window: Window7d, WindowMinutes: 10080, UsedPct: 30, ResetsAt: now.Add(48 * time.Hour)}}})
	snap := tr.Snapshot()
	// claude: 62% used after 1h of the 5h window -> 62%/h, 38% left = 36m, well before the 4h reset.
	got := StatusText(snap)
	if got != "◑ claude 62% · 36m left" {
		t.Fatalf("%q", got)
	}
	if StatusSeverity(snap) != "ok" {
		t.Fatal("severity")
	}
	// Lasting limit shows the reset countdown instead.
	s2 := Snapshot{Agents: []AgentUsage{{Agent: "codex", Limits: []Limit{{Window: "7d", UsedPct: 31, ResetsInSec: 2*3600 + 300}}}}}
	if got := StatusText(s2); got != "◔ codex 31% · ↻2h05m" {
		t.Fatalf("%q", got)
	}
	s3 := Snapshot{Agents: []AgentUsage{{Agent: "claude", Limits: []Limit{{Window: "5h", UsedPct: 95}}}}}
	if StatusSeverity(s3) != "err" || StatusText(s3) != "● claude 95%" {
		t.Fatalf("%q %s", StatusText(s3), StatusSeverity(s3))
	}
	if StatusText(Snapshot{}) != "" || StatusSeverity(Snapshot{}) != "" {
		t.Fatal("empty snapshot")
	}
	if Severity(69.9) != "ok" || Severity(70) != "warn" || Severity(89.9) != "warn" || Severity(90) != "err" {
		t.Fatal("thresholds")
	}
	if FormatDuration(30*time.Second) != "<1m" || FormatDuration(42*time.Minute) != "42m" || FormatDuration(26*time.Hour) != "1d2h" {
		t.Fatal("FormatDuration")
	}
}

func TestIngestAndReplayLog(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	now := time.Now()
	payload := json.RawMessage(`{"session_id":"x","rate_limits":{"five_hour":{"used_percentage":12,"resets_at":` + itoa(now.Add(time.Hour).Unix()) + `}}}`)
	if err := AppendLog(Report{Agent: "claude", Session: "s1", Time: now, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	_ = AppendLog(Report{Agent: "claude", Payload: json.RawMessage(`"garbage"`)})
	tr := NewTracker(Options{})
	tr.ReplayLog()
	snap := tr.Snapshot()
	if len(snap.Agents) != 1 || snap.Agents[0].Limits[0].UsedPct != 12 {
		t.Fatalf("%+v", snap)
	}
	if b, _ := os.ReadFile(LogPath()); len(b) != 0 {
		t.Fatalf("log not emptied: %q", b)
	}
	if err := tr.Ingest(Report{Agent: "grok", Payload: payload}); err == nil {
		t.Fatal("unknown agent accepted")
	}
}

func TestParseOpenCodeMessage(t *testing.T) {
	in, out, cache, cost, ok := parseOpenCodeMessage(`{"role":"assistant","cost":0.5,"tokens":{"input":10,"output":20,"reasoning":5,"cache":{"read":100,"write":7}}}`)
	if !ok || in != 10 || out != 25 || cache != 107 || cost != 0.5 {
		t.Fatalf("%d %d %d %v %v", in, out, cache, cost, ok)
	}
	if _, _, _, _, ok := parseOpenCodeMessage(`{"role":"user"}`); ok {
		t.Fatal("user message has no tokens")
	}
}

func TestReadOpenCode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE message (id TEXT, time_created INTEGER, data TEXT)`); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ins := func(at time.Time, data string) {
		if _, err := db.Exec(`INSERT INTO message VALUES (?,?,?)`, "m", at.UnixMilli(), data); err != nil {
			t.Fatal(err)
		}
	}
	ins(now.Add(-5*time.Minute), `{"role":"assistant","cost":0.25,"tokens":{"input":10,"output":20,"reasoning":0,"cache":{"read":70,"write":0}}}`)
	ins(now.Add(-5*time.Minute), `{"role":"user"}`)
	ins(now.Add(-72*time.Hour), `{"role":"assistant","tokens":{"input":999,"output":0,"cache":{}}}`)
	_ = db.Close()
	tot, err := ReadOpenCode(p, now)
	if err != nil {
		t.Fatal(err)
	}
	y, m, d := now.Date()
	if now.Add(-5 * time.Minute).Before(time.Date(y, m, d, 0, 0, 0, 0, now.Location())) {
		t.Skip("just after midnight")
	}
	if tot.TokensToday != 100 || tot.TokensTodayIO != 30 || tot.CostToday != 0.25 || tot.TokensLastHour != 30 {
		t.Fatalf("%+v", tot)
	}
	if _, err := ReadOpenCode(filepath.Join(t.TempDir(), "none.db"), now); err == nil {
		t.Fatal("missing db must error")
	}
}

func TestRefreshWiresSources(t *testing.T) {
	root := t.TempDir()
	cdir := filepath.Join(root, "codex", "2026", "12", "02")
	_ = os.MkdirAll(cdir, 0o755)
	reset := time.Now().Add(2 * time.Hour).Unix()
	_ = os.WriteFile(filepath.Join(cdir, "rollout-1.jsonl"), []byte(`{"timestamp":"`+time.Now().UTC().Format(time.RFC3339)+`","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":42}},"rate_limits":{"primary":{"used_percent":33,"window_minutes":300,"resets_at":`+itoa(reset)+`}}}}`+"\n"), 0o644)
	tr := NewTracker(Options{Sources: Sources{CodexSessions: filepath.Join(root, "codex"), ClaudeProjects: filepath.Join(root, "missing")}})
	tr.Refresh(context.Background(), false)
	snap := tr.Snapshot()
	if len(snap.Agents) != 1 || snap.Agents[0].Agent != model.AgentCodex || snap.Agents[0].Limits[0].UsedPct != 33 || snap.Agents[0].TokensToday != 42 {
		t.Fatalf("%+v", snap)
	}
}
