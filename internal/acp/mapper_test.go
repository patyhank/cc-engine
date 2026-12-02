package acp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

var update = flag.Bool("update", false, "rewrite golden files")

// replayFile feeds a jsonl file of session/update params through a Mapper and
// returns the final items (last version of each ID, in first-seen order) plus
// the side effects.
func replayFile(t *testing.T, name string, replay bool) map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	m := NewMapper("s1", "")
	m.Now = func() time.Time { return fixed }
	m.Replay = replay
	var order []model.ID
	latest := map[model.ID]model.OutputItem{}
	var effects []string
	versions := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		res := m.Apply(json.RawMessage(sc.Text()))
		for _, it := range res.Items {
			if _, ok := latest[it.ID]; !ok {
				order = append(order, it.ID)
			}
			latest[it.ID] = it
			versions++
		}
		if res.Commands != nil {
			effects = append(effects, "commands:"+(*res.Commands)[0].Name+"/"+(*res.Commands)[0].Hint)
		}
		if res.Mode != nil {
			effects = append(effects, "mode:"+*res.Mode)
		}
		if res.Title != nil {
			effects = append(effects, "title:"+*res.Title)
		}
		if res.Usage != nil {
			b, _ := json.Marshal(res.Usage)
			effects = append(effects, "usage:"+string(b))
		}
	}
	items := make([]model.OutputItem, 0, len(order))
	for _, id := range order {
		items = append(items, latest[id])
	}
	return map[string]any{"items": items, "effects": effects, "versions": versions}
}

func golden(t *testing.T, name string, got any) {
	t.Helper()
	b, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), b) {
		t.Fatalf("golden mismatch for %s:\n%s", name, b)
	}
}

func TestMapperGoldenBasic(t *testing.T) {
	golden(t, "basic.golden.json", replayFile(t, "basic.updates.jsonl", false))
}

func TestMapperGoldenReplay(t *testing.T) {
	golden(t, "replay.golden.json", replayFile(t, "replay.updates.jsonl", true))
}

func TestMapperInvariants(t *testing.T) {
	res := replayFile(t, "basic.updates.jsonl", false)
	items := res["items"].([]model.OutputItem)
	var asst, tools, plans, thoughts int
	ids := map[model.ID]bool{}
	for _, it := range items {
		if ids[it.ID] {
			t.Fatalf("duplicate id %s", it.ID)
		}
		ids[it.ID] = true
		switch {
		case it.Kind == model.OutAssistant:
			asst++
		case it.Kind == model.OutTool:
			tools++
		case it.Kind == model.OutNotice && it.Source == "plan":
			plans++
		case it.Kind == model.OutNotice && it.Source == "thought":
			thoughts++
		case it.Kind == model.OutUser:
			t.Fatal("live mode must not echo user chunks")
		}
	}
	// text before the tools and text after them are separate messages
	if asst != 2 || tools != 4 || plans != 1 || thoughts != 1 {
		t.Fatalf("asst=%d tools=%d plans=%d thoughts=%d", asst, tools, plans, thoughts)
	}
}

func TestDiffInfo(t *testing.T) {
	old := "a\nb\nc\n"
	for _, tc := range []struct {
		name       string
		old        *string
		new        string
		add, remov int
	}{
		{"new file", nil, "x\ny\n", 2, 0},
		{"replace middle", &old, "a\nB\nc\n", 1, 1},
		{"append", &old, "a\nb\nc\nd\n", 1, 0},
		{"delete all", &old, "", 0, 3},
		{"identical", &old, old, 0, 0},
	} {
		d := diffInfo("f", tc.old, tc.new)
		if d.Added != tc.add || d.Removed != tc.remov {
			t.Errorf("%s: +%d -%d, want +%d -%d", tc.name, d.Added, d.Removed, tc.add, tc.remov)
		}
	}
}

func TestMapperTerminalOutputInToolData(t *testing.T) {
	m := NewMapper("s1", "")
	m.TerminalOutput = func(id string) string { return "out of " + id }
	res := m.Update(json.RawMessage(`{"sessionUpdate":"tool_call","toolCallId":"x","title":"run","kind":"execute","content":[{"type":"terminal","terminalId":"term-9"}]}`))
	var d ToolData
	_ = json.Unmarshal(res.Items[0].Data, &d)
	if d.Text != "out of term-9" {
		t.Fatalf("%+v", d)
	}
	again := m.Touch("term-9")
	if len(again) != 1 || again[0].ID != res.Items[0].ID {
		t.Fatal("Touch must re-emit the same item")
	}
}

func TestMapperIgnoresGarbage(t *testing.T) {
	m := NewMapper("s1", "")
	for _, s := range []string{``, `{`, `{"sessionUpdate":"nope"}`, `{"sessionUpdate":"tool_call"}`, `{"sessionUpdate":"agent_message_chunk","content":{"type":"text"}}`} {
		if r := m.Update(json.RawMessage(s)); len(r.Items) != 0 {
			t.Errorf("%q produced items", s)
		}
	}
}
