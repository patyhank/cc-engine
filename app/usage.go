package app

// Usage / quota meters (docs/PLAN.md usage extension, claude-fuel idea).
//
// Data flow: claude's statusLine (injected via the per-session --settings,
// hooks.BuildClaudeSettings) runs "cc-engine statusline claude --session <id>";
// the relay forwards the JSON as IPC method "usage" -> Handler.Usage below ->
// usage.Tracker -> model.EvUsage event on the bus (forwarded to the WebViews as
// the usual "cce.event"). Reports stored in ~/.cce/usage.jsonl while the GUI
// was down are replayed when the tracker is created. Codex limits, claude
// transcript fallback and opencode totals are read on demand (throttled).
//
// FOR THE APP OWNER (hook-up, nothing here touches gui.go / app/web layout):
//
//  1. Frontend binding (already registered in bindings.go): usage.get ->
//     usage.Snapshot JSON {now, agents:[{agent, limits:[{window, usedPct,
//     resetsAt, resetsInSec, burnPctPerHour, estTimeToLimitSec,
//     exhaustsBeforeReset, severity}], tokensToday, tokensTodayIo, costToday,
//     burnRatePerHour, estTimeToLimit, block, model, source, updatedAt}]}.
//     usage.get also accepts {"force":true} to bypass the scan throttle.
//  2. Panel: app/web/usage.html (needs common.js/common.css only). Embed it as
//     an iframe/WebView panel or a tab: panel.html?view=usage can load it, or
//     open usage.html directly. It calls cce.call("usage.get") on load and
//     every 30s and listens to cce.event kind "usage".
//  3. Native status bar: call UsageStatusText() (a string, "" when there is no
//     data, e.g. "◕ claude 62% · 1h12m left" or "◔ codex 31% · ↻2h05m") from
//     the status-bar refresh (once every ~30s and on each "usage" bus event,
//     bus.Subscribe(model.EvUsage)); colour it with UsageStatusSeverity()
//     ("ok" -> ok #6CCB5F, "warn" -> warn #F2C661, "err" -> err #FF99A4);
//     clicking it should open the usage panel. Hide the item when "".
//  4. Optional: call StartUsage(ctx, svc) once after svc.Start(ctx) to refresh
//     in the background and push "usage" events without anyone polling; without
//     it everything still works on demand.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/agents"
	"github.com/patyhank/cc-engine/internal/ipc"
	"github.com/patyhank/cc-engine/internal/usage"
	"github.com/patyhank/cc-engine/pkg/model"
)

var (
	usageMu sync.Mutex
	usageTr *usage.Tracker
)

// usageTracker returns the process-wide tracker, creating it (and replaying
// ~/.cce/usage.jsonl) on first use.
func usageTracker(s *Services) *usage.Tracker {
	usageMu.Lock()
	defer usageMu.Unlock()
	if usageTr == nil {
		usageTr = usage.NewTracker(usage.Options{Sources: usage.DefaultSources()})
		usageTr.ReplayLog()
	}
	if s != nil && s.Bus != nil {
		usageTr.SetPublish(s.Bus.Publish)
	}
	return usageTr
}

// Usage implements ipc.UsageHandler: one statusline report from a relay.
func (h *Handler) Usage(_ context.Context, req ipc.UsageRequest) error {
	if h.s.Sessions != nil && req.Session != "" {
		if l := statuslineModel(req.Payload); l != "" {
			h.s.Sessions.SetLiveModel(model.ID(req.Session), l)
		}
	}
	return usageTracker(h.s).Ingest(usage.Report{Agent: req.Agent, Session: req.Session, Time: req.Time, Payload: req.Payload})
}

// statuslineModel is the label of the model in a statusLine JSON payload
// ("Claude Opus 5.5"), "" when it names none.
func statuslineModel(raw []byte) string {
	var p struct {
		Model json.RawMessage `json:"model"`
	}
	if json.Unmarshal(raw, &p) != nil || len(p.Model) == 0 {
		return ""
	}
	var m struct{ ID, DisplayName string }
	var s string
	switch {
	case json.Unmarshal(p.Model, &s) == nil:
		m.ID = s
	case json.Unmarshal(p.Model, &struct {
		ID          *string `json:"id"`
		DisplayName *string `json:"display_name"`
	}{&m.ID, &m.DisplayName}) != nil:
		return ""
	}
	if strings.HasPrefix(m.ID, "claude-") {
		if mi := agents.ResolveClaudeModel(m.ID); mi.Label != "" {
			return mi.Label
		}
	}
	if m.DisplayName != "" {
		if !strings.HasPrefix(strings.ToLower(m.DisplayName), "claude") && strings.HasPrefix(m.ID, "claude") {
			return "Claude " + m.DisplayName
		}
		return m.DisplayName
	}
	return m.ID
}

var _ ipc.UsageHandler = (*Handler)(nil)

// usageGet is the binding handler of usage.get.
func (b *Bindings) usageGet(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decode[struct {
		Force bool `json:"force"`
	}](raw)
	if err != nil {
		return nil, err
	}
	tr := usageTracker(b.s)
	tr.Refresh(ctx, a.Force)
	return tr.Snapshot(), nil
}

// UsageStatusText is the status-bar meter text ("" when nothing to show).
func UsageStatusText() string { return usage.StatusText(usageTracker(nil).Snapshot()) }

// UsageStatusSeverity is the colour class of UsageStatusText: "ok", "warn",
// "err" or "".
func UsageStatusSeverity() string { return usage.StatusSeverity(usageTracker(nil).Snapshot()) }

// StartUsage refreshes the meters in the background every minute and
// publishes EvUsage events. Optional, see the hook-up notes above.
func StartUsage(ctx context.Context, s *Services) {
	go usageTracker(s).Run(ctx, time.Minute)
}
