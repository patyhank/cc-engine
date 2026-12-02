package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/internal/bus"
	"github.com/patyhank/cc-engine/pkg/model"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendFile(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

func kinds(items []model.OutputItem) []model.OutputKind {
	var k []model.OutputKind
	for _, it := range items {
		k = append(k, it.Kind)
	}
	return k
}

const claudeFixture = `{"type":"mode","mode":"normal","sessionId":"s1"}
{"type":"user","isSidechain":false,"message":{"role":"user","content":"修正登出競態"},"timestamp":"2026-12-01T10:00:00.000Z"}
{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"text","text":"<system-reminder>ignore me</system-reminder>"}]},"timestamp":"2026-12-01T10:00:01.000Z"}
{"type":"user","isMeta":true,"message":{"role":"user","content":"<command-name>/clear</command-name>"},"timestamp":"2026-12-01T10:00:01.000Z"}
{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"}]},"timestamp":"2026-12-01T10:00:02.000Z"}
{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"我先看 **auth** 模組。"}]},"timestamp":"2026-12-01T10:00:03.000Z"}
{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Edit","input":{"file_path":"C:\\repo\\auth\\rotate.go","old_string":"a\nb","new_string":"a\nb\nc\nd"}}]},"timestamp":"2026-12-01T10:00:04.000Z"}
{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"ok","is_error":false}]},"timestamp":"2026-12-01T10:00:05.000Z"}
{"type":"assistant","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"sidechain"}]},"timestamp":"2026-12-01T10:00:06.000Z"}
{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"tool_use","id":"tu2","name":"Bash","input":{"command":"go test ./...","description":"跑測試"}}]},"timestamp":"2026-12-01T10:00:07.000Z"}
{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu2","content":"FAIL","is_error":true}]},"timestamp":"2026-12-01T10:00:08.000Z"}
`

func TestClaudeParse(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s1.jsonl")
	writeFile(t, p, claudeFixture)
	s := New(nil)
	if err := s.Ingest("sess", model.AgentClaude, p); err != nil {
		t.Fatal(err)
	}
	got := s.List("sess", 0)
	want := []model.OutputKind{model.OutUser, model.OutAssistant, model.OutTool, model.OutTool}
	if len(got) != len(want) {
		t.Fatalf("kinds = %v, want %v", kinds(got), want)
	}
	for i := range want {
		if got[i].Kind != want[i] {
			t.Fatalf("item %d kind = %s, want %s", i, got[i].Kind, want[i])
		}
		if got[i].Session != "sess" {
			t.Fatalf("session not set: %+v", got[i])
		}
	}
	if got[0].Text != "修正登出競態" || got[0].Time.Year() != 2026 {
		t.Fatalf("user item: %+v", got[0])
	}
	if tc := got[2].Tool; tc.Name != "Edit" || tc.Summary != "auth/rotate.go · +4 −2" || tc.Status != "ok" {
		t.Fatalf("edit tool: %+v", tc)
	}
	if tc := got[3].Tool; tc.Summary != "跑測試" || tc.Status != "error" {
		t.Fatalf("bash tool: %+v", tc)
	}
}

func TestIncrementalTailAndPartialLine(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	line1 := `{"type":"user","message":{"role":"user","content":"one"},"timestamp":"2026-12-01T10:00:00Z"}` + "\n"
	line2 := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"two"}]},"timestamp":"2026-12-01T10:00:01Z"}`
	writeFile(t, p, line1+line2[:30]) // second line incomplete
	b := bus.New()
	ch, cancel := b.Subscribe(model.EvOutput)
	defer cancel()
	s := New(b)
	if err := s.Ingest("x", model.AgentClaude, p); err != nil {
		t.Fatal(err)
	}
	if n := len(s.List("x", 0)); n != 1 {
		t.Fatalf("after partial: %d items, want 1", n)
	}
	appendFile(t, p, line2[30:]+"\n")
	if err := s.Ingest("x", model.AgentClaude, p); err != nil {
		t.Fatal(err)
	}
	// repeated ingest must not duplicate
	if err := s.Ingest("x", model.AgentClaude, p); err != nil {
		t.Fatal(err)
	}
	got := s.List("x", 0)
	if len(got) != 2 || got[1].Text != "two" {
		t.Fatalf("items: %+v", got)
	}
	if len(ch) != 2 {
		t.Fatalf("published %d events, want 2", len(ch))
	}
	ev := <-ch
	var it model.OutputItem
	if err := json.Unmarshal(ev.Data, &it); err != nil || it.Text != "one" || ev.Session != "x" {
		t.Fatalf("event: %+v / %v", ev, err)
	}
	// truncation resets
	writeFile(t, p, line1)
	if err := s.Ingest("x", model.AgentClaude, p); err != nil {
		t.Fatal(err)
	}
	if n := len(s.List("x", 0)); n != 3 {
		t.Fatalf("after truncate+reparse: %d, want 3", n)
	}
}

func TestRingCapAndReplace(t *testing.T) {
	s := New(nil, WithCap(3))
	for i := 0; i < 5; i++ {
		s.Append(model.OutputItem{ID: model.ID("a" + string(rune('0'+i))), Session: "s", Kind: model.OutUser, Text: "m"})
	}
	got := s.List("s", 0)
	if len(got) != 3 || got[0].ID != "a2" {
		t.Fatalf("ring: %+v", got)
	}
	s.Append(model.OutputItem{ID: "a3", Session: "s", Kind: model.OutUser, Text: "changed"})
	got = s.List("s", 2)
	if len(got) != 2 || got[0].Text != "changed" {
		t.Fatalf("replace: %+v", got)
	}
	s.Forget("s")
	if len(s.List("s", 0)) != 0 {
		t.Fatal("forget")
	}
}

func TestCodexParse(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rollout-x.jsonl")
	writeFile(t, p, strings.Join([]string{
		`{"timestamp":"2026-12-01T10:00:00Z","type":"session_meta","payload":{"id":"x"}}`,
		`{"timestamp":"2026-12-01T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>cwd</environment_context>"}]}}`,
		`{"timestamp":"2026-12-01T10:00:02Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"加上重試"}]}}`,
		`{"timestamp":"2026-12-01T10:00:03Z","type":"event_msg","payload":{"type":"user_message","message":"加上重試"}}`,
		`{"timestamp":"2026-12-01T10:00:04Z","type":"response_item","payload":{"type":"reasoning","summary":[]}}`,
		`{"timestamp":"2026-12-01T10:00:05Z","type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"command\":[\"bash\",\"-lc\",\"go test ./...\"]}","call_id":"c1"}}`,
		`{"timestamp":"2026-12-01T10:00:06Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c1","output":"{\"output\":\"x\",\"metadata\":{\"exit_code\":1}}"}}`,
		`{"timestamp":"2026-12-01T10:00:07Z","type":"response_item","payload":{"type":"custom_tool_call","name":"apply_patch","call_id":"c2","input":"*** Begin Patch\n*** Update File: pkg/auth/rotate.go\n@@\n-old\n+new1\n+new2\n*** End Patch"}}`,
		`{"timestamp":"2026-12-01T10:00:08Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c2","output":"ok"}}`,
		`{"timestamp":"2026-12-01T10:00:09Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"完成。"}]}}`,
	}, "\n")+"\n")
	s := New(nil)
	if err := s.Ingest("c", model.AgentCodex, p); err != nil {
		t.Fatal(err)
	}
	got := s.List("c", 0)
	want := []model.OutputKind{model.OutUser, model.OutTool, model.OutTool, model.OutAssistant}
	if len(got) != len(want) {
		t.Fatalf("kinds = %v", kinds(got))
	}
	if got[0].Text != "加上重試" {
		t.Fatalf("user: %q", got[0].Text)
	}
	if tc := got[1].Tool; tc.Summary != "go test ./..." || tc.Status != "error" {
		t.Fatalf("shell: %+v", tc)
	}
	if tc := got[2].Tool; tc.Summary != "auth/rotate.go · +2 −1" || tc.Status != "ok" {
		t.Fatalf("patch: %+v", tc)
	}
}

func TestGrokParse(t *testing.T) {
	p := filepath.Join(t.TempDir(), "chat_history.jsonl")
	writeFile(t, p, strings.Join([]string{
		`{"type":"system","content":"sys"}`,
		`{"type":"user","content":[{"type":"text","text":"reminder"}],"synthetic_reason":"system_reminder"}`,
		`{"type":"user","content":[{"type":"text","text":"列出目錄"}],"prompt_index":1}`,
		`{"type":"reasoning","id":"r","summary":[]}`,
		`{"type":"assistant","content":"好","tool_calls":[{"id":"t1","name":"read_file","arguments":"{\"path\":\"/a/b/c.go\"}"}],"model_id":"grok"}`,
		`{"type":"tool_result","tool_call_id":"t1","content":"..."}`,
		`{"type":"assistant","content":"done"}`,
	}, "\n")+"\n")
	s := New(nil)
	if err := s.Ingest("g", model.AgentGrok, p); err != nil {
		t.Fatal(err)
	}
	got := s.List("g", 0)
	want := []model.OutputKind{model.OutUser, model.OutAssistant, model.OutTool, model.OutAssistant}
	if len(got) != len(want) {
		t.Fatalf("kinds = %v", kinds(got))
	}
	if tc := got[2].Tool; tc.Name != "read_file" || tc.Summary != "b/c.go" || tc.Status != "ok" {
		t.Fatalf("tool: %+v", tc)
	}
}

func TestOpenCodeStorageAndExport(t *testing.T) {
	root := t.TempDir()
	msgDir := filepath.Join(root, "message", "ses_1")
	writeFile(t, filepath.Join(msgDir, "msg_001.json"), `{"id":"msg_001","role":"user","time":{"created":1767261600000}}`)
	writeFile(t, filepath.Join(msgDir, "msg_002.json"), `{"id":"msg_002","role":"assistant","time":{"created":1767261601000}}`)
	writeFile(t, filepath.Join(root, "part", "msg_001", "prt_1.json"), `{"id":"prt_1","type":"text","text":"你好"}`)
	writeFile(t, filepath.Join(root, "part", "msg_002", "prt_1.json"), `{"id":"prt_1","type":"step-start"}`)
	writeFile(t, filepath.Join(root, "part", "msg_002", "prt_2.json"), `{"id":"prt_2","type":"tool","tool":"edit","state":{"status":"running","input":{"filePath":"/x/y/z.go","oldString":"a","newString":"a\nb"}}}`)
	s := New(nil)
	if err := s.Ingest("o", model.AgentOpenCode, msgDir); err != nil {
		t.Fatal(err)
	}
	got := s.List("o", 0)
	if len(got) != 2 || got[0].Kind != model.OutUser || got[1].Tool.Summary != "y/z.go · +2 −1" || got[1].Tool.Status != "running" {
		t.Fatalf("storage: %+v", got)
	}
	// no change -> no duplicates; status flips -> replaced in place
	_ = s.Ingest("o", model.AgentOpenCode, msgDir)
	writeFile(t, filepath.Join(root, "part", "msg_002", "prt_2.json"), `{"id":"prt_2","type":"tool","tool":"edit","state":{"status":"completed","input":{"filePath":"/x/y/z.go","oldString":"a","newString":"a\nb"}}}`)
	writeFile(t, filepath.Join(root, "part", "msg_002", "prt_3.json"), `{"id":"prt_3","type":"text","text":"好了"}`)
	_ = s.Ingest("o", model.AgentOpenCode, msgDir)
	got = s.List("o", 0)
	if len(got) != 3 || got[1].Tool.Status != "ok" || got[2].Text != "好了" {
		t.Fatalf("update: %+v", got)
	}

	exp := filepath.Join(t.TempDir(), "export.json")
	writeFile(t, exp, `{"info":{"id":"ses_1"},"messages":[{"info":{"id":"m1","role":"user","time":{"created":1767261600000}},"parts":[{"type":"text","text":"hi"}]},{"info":{"id":"m2","role":"assistant"},"parts":[{"type":"text","text":"yo"}]}]}`)
	s2 := New(nil)
	if err := s2.Ingest("e", model.AgentOpenCode, exp); err != nil {
		t.Fatal(err)
	}
	if got := s2.List("e", 0); len(got) != 2 || got[1].Text != "yo" {
		t.Fatalf("export: %+v", got)
	}
}

func TestUnsupported(t *testing.T) {
	s := New(nil)
	p := filepath.Join(t.TempDir(), "rollout-a.jsonl.zst")
	writeFile(t, p, "x")
	if err := s.Ingest("a", model.AgentCodex, p); err == nil {
		t.Fatal("want error for .zst")
	}
	if err := s.Ingest("a", model.AgentAgy, filepath.Join(t.TempDir(), "x.pb")); err == nil {
		t.Fatal("want error for agy binary store")
	}
	if err := s.Ingest("a", model.AgentClaude, filepath.Join(t.TempDir(), "missing.jsonl")); err == nil {
		t.Fatal("want error for missing file")
	}
}

func TestSummarizeTool(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"Write", `{"file_path":"/a/b/c.go","content":"1\n2\n3"}`, "b/c.go · +3"},
		{"Read", `{"file_path":"C:\\x\\y\\z.txt"}`, "y/z.txt"},
		{"Grep", `{"pattern":"func main"}`, "func main"},
		{"MultiEdit", `{"file_path":"/a/b.go","edits":[{"old_string":"x","new_string":"x\ny"},{"old_string":"p\nq","new_string":"p"}]}`, "a/b.go · +3 −3"},
		{"mcp__x__thing", `{"query":"hello"}`, "hello"},
	}
	for _, c := range cases {
		var m map[string]any
		if err := json.Unmarshal([]byte(c.in), &m); err != nil {
			t.Fatal(err)
		}
		if got := summarizeTool(c.name, m); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestGenericAgy(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agy.jsonl")
	writeFile(t, p, `{"role":"user","text":"hi"}`+"\n"+`{"role":"model","content":[{"type":"text","text":"yo"}]}`+"\n")
	s := New(nil)
	if err := s.Ingest("y", model.AgentAgy, p); err != nil {
		t.Fatal(err)
	}
	if got := s.List("y", 0); len(got) != 2 || got[1].Kind != model.OutAssistant {
		t.Fatalf("%+v", got)
	}
}
