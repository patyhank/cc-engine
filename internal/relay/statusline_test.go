package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/ipc"
	"github.com/patyhank/cc-engine/internal/usage"
)

var usageGot = make(chan ipc.UsageRequest, 4)

// Usage makes the fake GUI an ipc.UsageHandler.
func (f *fakeGUI) Usage(_ context.Context, r ipc.UsageRequest) error {
	usageGot <- r
	return nil
}

func statusJSON() string {
	return `{"session_id":"abc","model":{"display_name":"Opus"},"context_window":{"used_percentage":40},"rate_limits":{"five_hour":{"used_percentage":62,"resets_at":` +
		string(mustJSONNum(time.Now().Add(72*time.Minute).Unix())) + `}}}`
}

func mustJSONNum(n int64) []byte { b, _ := json.Marshal(n); return b }

func TestStatusLineInboxFallbackAndFastExit(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	var out bytes.Buffer
	start := time.Now()
	if err := runStatusLine([]string{"claude", "--session", "s-1"}, strings.NewReader(statusJSON()), &out); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("relay took %v with no GUI", d)
	}
	txt := out.String()
	if !strings.Contains(txt, "Opus") || !strings.Contains(txt, "5h 62%") || !strings.Contains(txt, "ctx 40%") || strings.Count(txt, "\n") != 1 {
		t.Fatalf("stdout %q", txt)
	}
	b, err := os.ReadFile(usage.LogPath())
	if err != nil {
		t.Fatal(err)
	}
	var rep usage.Report
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(b))), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Agent != "claude" || rep.Session != "s-1" || !strings.Contains(string(rep.Payload), "rate_limits") {
		t.Fatalf("%+v", rep)
	}
	// The GUI replays the log into the tracker.
	tr := usage.NewTracker(usage.Options{})
	tr.ReplayLog()
	if s := tr.Snapshot(); len(s.Agents) != 1 || s.Agents[0].Limits[0].UsedPct != 62 {
		t.Fatalf("%+v", s)
	}
}

func TestStatusLineForwardsToGUI(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	startGUIFake(t)
	var out bytes.Buffer
	if err := runStatusLine([]string{"claude", "--session", "s-2"}, strings.NewReader(statusJSON()), &out); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-usageGot:
		if r.Agent != "claude" || r.Session != "s-2" || !strings.Contains(string(r.Payload), "five_hour") {
			t.Fatalf("%+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("GUI got no usage report")
	}
	if _, err := os.Stat(usage.LogPath()); err == nil {
		t.Fatal("log written although the GUI took the report")
	}
	if !strings.Contains(out.String(), "5h 62%") {
		t.Fatalf("stdout %q", out.String())
	}
}

func TestStatusLineBadInput(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	var out bytes.Buffer
	for _, in := range []string{"", "garbage"} {
		if err := runStatusLine([]string{"claude"}, strings.NewReader(in), &out); err != nil {
			t.Fatal(err)
		}
	}
	if out.Len() != 0 {
		t.Fatalf("stdout %q", out.String())
	}
}
