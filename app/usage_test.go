package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/ipc"
	"github.com/patyhank/cc-engine/internal/usage"
	"github.com/patyhank/cc-engine/pkg/model"
)

func TestUsageBindingAndIPC(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	svc, _ := newTestServices(t)
	usageMu.Lock()
	usageTr = usage.NewTracker(usage.Options{}) // no real home scans in tests
	usageMu.Unlock()
	t.Cleanup(func() { usageMu.Lock(); usageTr = nil; usageMu.Unlock() })

	ch, cancel := svc.Bus.Subscribe(model.EvUsage)
	defer cancel()
	b := NewBindings(svc)
	found := false
	for _, m := range b.Methods() {
		found = found || m == "usage.get"
	}
	if !found {
		t.Fatal("usage.get not registered")
	}
	if UsageStatusText() != "" {
		t.Fatal("status text before any data")
	}
	payload := json.RawMessage(`{"session_id":"x","rate_limits":{"five_hour":{"used_percentage":71,"resets_at":` + itoa64(time.Now().Add(time.Hour).Unix()) + `}}}`)
	if err := NewHandler(svc).Usage(context.Background(), ipc.UsageRequest{Agent: "claude", Session: "s", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-ch:
		if ev.Kind != model.EvUsage {
			t.Fatalf("%+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no usage event on the bus")
	}
	res, err := b.Call(context.Background(), "usage.get", json.RawMessage(`{"force":true}`))
	if err != nil {
		t.Fatal(err)
	}
	snap := res.(usage.Snapshot)
	if len(snap.Agents) != 1 || snap.Agents[0].Limits[0].UsedPct != 71 || snap.Agents[0].Limits[0].Severity != "warn" {
		t.Fatalf("%+v", snap)
	}
	if s := UsageStatusText(); s == "" || UsageStatusSeverity() != "warn" {
		t.Fatalf("%q %q", s, UsageStatusSeverity())
	}
}

func itoa64(n int64) string { b, _ := json.Marshal(n); return string(b) }
