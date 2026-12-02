package rootcause

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// postHost records UI().Post messages and serves a session output.
type postHost struct {
	*fakeHost
	pmu    sync.Mutex
	posts  []map[string]any
	output []model.OutputItem
}

type postUI struct {
	extapi.UIAPI
	h *postHost
}

func (h *postHost) UI() extapi.UIAPI { return &postUI{extapi.UIAPI((*fakeUI)(h.fakeHost)), h} }
func (h *postHost) Sessions() extapi.SessionsAPI {
	return &outSess{extapi.SessionsAPI((*fakeSess)(h.fakeHost)), h}
}
func (u *postUI) Post(_ string, msg any) error {
	m, _ := msg.(map[string]any)
	u.h.pmu.Lock()
	u.h.posts = append(u.h.posts, m)
	u.h.pmu.Unlock()
	return nil
}

type outSess struct {
	extapi.SessionsAPI
	h *postHost
}

func (s *outSess) Output(model.ID, int) []model.OutputItem { return s.h.output }

func newRunExt(t *testing.T) (*Ext, *postHost) {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	fh := &fakeHost{dir: t.TempDir(), sess: model.Session{ID: "s", Title: "併發登出", Project: "p1"}}
	h := &postHost{fakeHost: fh}
	e := New()
	if err := e.Activate(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	return e, h
}

func only(t *testing.T, e *Ext) Run {
	t.Helper()
	rs := e.Runs()
	if len(rs) != 1 {
		t.Fatalf("runs: %+v", rs)
	}
	return rs[0]
}

func TestRunLifecycle(t *testing.T) {
	e, h := newRunExt(t)
	ctx := context.Background()
	h.output = []model.OutputItem{{Kind: model.OutUser, Text: "登出後偶爾 401"}, {Kind: model.OutTool, Time: time.Now(), Tool: &model.ToolCall{Name: "Read", Summary: "auth.go"}}}
	if err := e.cmdStart(ctx, h, extapi.CommandContext{Session: "s"}); err != nil {
		t.Fatal(err)
	}
	r := only(t, e)
	if r.Status != StatusSubmitted || r.Project != "p1" || r.Title != "併發登出" || r.Symptom != "登出後偶爾 401" || !r.Active() {
		t.Fatalf("after start: %+v", r)
	}
	if r.Activity != "Read auth.go" {
		t.Fatalf("activity should fall back to session output: %q", r.Activity)
	}
	// the injected prompt must not become the symptom
	e.OnHook(ctx, h, model.HookEvent{Name: "UserPromptSubmit", Prompt: RCAPrompt}, "s")
	// first tool activity -> analyzing
	raw := json.RawMessage(`{"tool_input":{"command":"go test ./auth/..."}}`)
	e.OnHook(ctx, h, model.HookEvent{Name: "PostToolUse", Tool: "Bash", Raw: raw}, "s")
	r = only(t, e)
	if r.Status != StatusAnalyzing || r.Activity != "Bash go test ./auth/..." {
		t.Fatalf("after tool: %+v", r)
	}
	// streamed layers
	if _, err := e.Progress("s", Progress{Layer: "l1", Text: "token 刷新沒有鎖", Evidence: []string{"auth/rotate.go:42"}}); err != nil {
		t.Fatal(err)
	}
	res, _ := e.Progress("s", Progress{Layer: "L2", Text: "兩個請求同時刷新 [HYPOTHESIS]"})
	if res["layers"].(int) != 2 {
		t.Fatalf("progress result: %v", res)
	}
	r = only(t, e)
	if len(r.Layers) != 2 || r.Layers[0].Level != "L1" || len(r.Layers[0].Evidence) != 1 || r.Layers[0].Hypothesis || !r.Layers[1].Hypothesis {
		t.Fatalf("layers: %+v", r.Layers)
	}
	// analyze (backwards compatible: plain report, no progress calls needed)
	if _, err := e.Analyze(ctx, "s", Report{Symptom: "401", Cause: "no lock", Mechanism: "race on refresh",
		WhyPossible: "design gap", WhyNotCaught: "no test", Siblings: []string{"x.go"}, Prevention: "regression test", Skeptic: new(bool)}); err != nil {
		t.Fatal(err)
	}
	r = only(t, e)
	if r.Status != StatusAnalyzed || len(r.Layers) != 5 || r.MeetsDepth == nil || r.Depth == "" {
		t.Fatalf("after analyze: %+v", r)
	}
	if got := r.layer("L1"); got.Text != "no lock" || len(got.Evidence) != 1 {
		t.Fatalf("analyze must keep streamed evidence: %+v", got)
	}
	if !strings.Contains(r.layer("L3").Text, "design gap") {
		t.Fatalf("L3: %+v", r.layer("L3"))
	}
	// tool activity after analyze keeps the status
	e.OnHook(ctx, h, model.HookEvent{Name: "PostToolUse", Tool: "Grep", Raw: json.RawMessage(`{"tool_input":{"pattern":"refresh"}}`)}, "s")
	if r = only(t, e); r.Status != StatusAnalyzed || r.Activity != "Grep refresh" {
		t.Fatalf("status regressed: %+v", r)
	}
	// record closes it
	if _, err := e.Record("s", Report{Symptom: "401", Cause: "no lock"}); err != nil {
		t.Fatal(err)
	}
	r = only(t, e)
	if r.Status != StatusRecorded || r.DefectID == "" || r.Active() || r.Ended.IsZero() {
		t.Fatalf("after record: %+v", r)
	}
	if _, err := e.Progress("s", Progress{Layer: "L0", Text: "again"}); err != nil || len(e.Runs()) != 2 {
		t.Fatalf("progress after record should open a new run: %v %d", err, len(e.Runs()))
	}
	h.pmu.Lock()
	n := len(h.posts)
	h.pmu.Unlock()
	if n < 8 {
		t.Fatalf("expected live posts for every change, got %d", n)
	}
}

func TestRunAbandonAndPersistence(t *testing.T) {
	e, h := newRunExt(t)
	ctx := context.Background()
	_ = e.cmdStart(ctx, h, extapi.CommandContext{Session: "s"})
	first := only(t, e)
	// pressing again supersedes the earlier run
	_ = e.cmdStart(ctx, h, extapi.CommandContext{Session: "s"})
	rs := e.Runs()
	if len(rs) != 2 || rs[0].Status != StatusAbandoned || rs[0].ID != first.ID || rs[1].Status != StatusSubmitted {
		t.Fatalf("supersede: %+v", rs)
	}
	// restart: a new Ext on the same storage sees the runs
	e2 := New()
	if err := e2.Activate(ctx, h); err != nil {
		t.Fatal(err)
	}
	if got := e2.Runs(); len(got) != 2 || got[1].Status != StatusSubmitted {
		t.Fatalf("not persisted: %+v", got)
	}
	// user cancel
	if _, ok := e2.CancelRun(rs[1].ID, "使用者取消"); !ok {
		t.Fatal("cancel failed")
	}
	if _, ok := e2.CancelRun(rs[1].ID, "again"); ok {
		t.Fatal("cancelling a finished run must fail")
	}
	// session end without record
	_ = e2.cmdStart(ctx, h, extapi.CommandContext{Session: "s"})
	e2.OnHook(ctx, h, model.HookEvent{Name: "SessionEnd"}, "s")
	rs = e2.Runs()
	if last := rs[len(rs)-1]; last.Status != StatusAbandoned || !strings.Contains(last.Note, "未記錄") {
		t.Fatalf("session end: %+v", last)
	}
	if !e2.RemoveRun(rs[0].ID) || len(e2.Runs()) != len(rs)-1 {
		t.Fatal("remove finished run")
	}
}

func TestRunsAbandonedWhenSessionGone(t *testing.T) {
	e, h := newRunExt(t)
	_ = e.cmdStart(context.Background(), h, extapi.CommandContext{Session: "s"})
	h.sess = model.Session{} // the session no longer exists (app restarted)
	if r := only(t, e); r.Status != StatusAbandoned {
		t.Fatalf("%+v", r)
	}
}

func TestProgressToolHandler(t *testing.T) {
	e, _ := newRunExt(t)
	var tool extapi.MCPTool
	for _, mt := range e.tools() {
		if mt.Name == "progress" {
			tool = mt
		}
	}
	if tool.Handle == nil || !json.Valid(tool.InputSchema) {
		t.Fatal("progress tool missing or bad schema")
	}
	ctx := context.Background()
	if _, err := tool.Handle(ctx, nil, "s", json.RawMessage(`{"layer":"L9","text":"x"}`)); err == nil {
		t.Fatal("bad layer must fail")
	}
	if _, err := tool.Handle(ctx, nil, "s", json.RawMessage(`{"layer":"L0","text":" "}`)); err == nil {
		t.Fatal("empty text must fail")
	}
	if _, err := tool.Handle(ctx, nil, "", json.RawMessage(`{"layer":"L0","text":"x"}`)); err == nil {
		t.Fatal("no session must fail")
	}
	out, err := tool.Handle(ctx, nil, "s", json.RawMessage(`{"layer":"L0","text":"401","evidence":["log: 401 at 12:00"," "],"hypothesis":true}`))
	if err != nil || out.(map[string]any)["next"] != "下一層：L1。" {
		t.Fatalf("%v %v", out, err)
	}
	r := only(t, e) // agent-initiated run is created on demand
	if r.Status != StatusAnalyzing || len(r.Layers[0].Evidence) != 1 || !r.Layers[0].Hypothesis {
		t.Fatalf("%+v", r)
	}
	for _, l := range []string{"L1", "L2", "L3", "L4"} {
		out, _ = e.Progress("s", Progress{Layer: l, Text: l})
	}
	if !strings.Contains(out.(map[string]any)["next"].(string), "rootcause_analyze") {
		t.Fatalf("%v", out)
	}
}

func TestPanelRunMethods(t *testing.T) {
	e, h := newRunExt(t)
	ctx := context.Background()
	res, err := e.HandlePanel(ctx, "rootcause", "start", json.RawMessage(`{"session":"s"}`))
	if err != nil || len(res.(map[string]any)["runs"].([]Run)) != 1 {
		t.Fatalf("%v %v", res, err)
	}
	if len(h.fakeHost.sent) != 1 {
		t.Fatal("prompt not sent")
	}
	st, _ := e.HandlePanel(ctx, "rootcause", "state", nil)
	runs := st.(map[string]any)["runs"].([]Run)
	if len(runs) != 1 {
		t.Fatalf("%+v", st)
	}
	args, _ := json.Marshal(map[string]any{"id": runs[0].ID})
	res, _ = e.HandlePanel(ctx, "rootcause", "cancel", args)
	if res.(map[string]any)["runs"].([]Run)[0].Status != StatusAbandoned {
		t.Fatalf("%v", res)
	}
	res, _ = e.HandlePanel(ctx, "rootcause", "remove", args)
	if len(res.(map[string]any)["runs"].([]Run)) != 0 {
		t.Fatalf("%v", res)
	}
}

func TestParseLayer(t *testing.T) {
	for in, want := range map[string]string{"L0": "L0", "l4": "L4", " 2 ": "L2"} {
		if got, ok := ParseLayer(in); !ok || got != want {
			t.Errorf("%q -> %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "L5", "LL1", "x"} {
		if _, ok := ParseLayer(in); ok {
			t.Errorf("%q should be invalid", in)
		}
	}
}
