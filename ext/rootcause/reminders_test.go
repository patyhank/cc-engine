package rootcause

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

type remHost struct {
	*fakeHost
	props []extapi.Proposal
	from  []model.ID
	out   []model.OutputItem
}

type remTasks struct{ h *remHost }

func (h *remHost) Tasks() extapi.TasksAPI { return remTasks{h} }
func (t remTasks) Propose(_ context.Context, from model.ID, p extapi.Proposal) (model.Task, error) {
	t.h.props = append(t.h.props, p)
	t.h.from = append(t.h.from, from)
	return model.Task{ID: "t-1"}, nil
}
func (remTasks) Get(model.ID) (model.Task, bool)                    { return model.Task{}, false }
func (remTasks) Wait(context.Context, model.ID) (model.Task, error) { return model.Task{}, nil }
func (remTasks) Supplement(model.ID, model.Supplement) error        { return nil }
func (h *remHost) Sessions() extapi.SessionsAPI                     { return remSess{h} }

type remSess struct{ h *remHost }

func (s remSess) List() []model.Session { return nil }
func (s remSess) Get(model.ID) (model.Session, bool) {
	return model.Session{ID: "s-1", Title: "溫室", Project: "p1", Folder: "C:/repo", Agent: "claude", Model: "opus"}, true
}
func (s remSess) Send(id model.ID, text string, q bool) error {
	return (*fakeSess)(s.h.fakeHost).Send(id, text, q)
}
func (s remSess) Output(model.ID, int) []model.OutputItem { return s.h.out }

func remSetup(t *testing.T) (*Ext, *remHost, Defect) {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	h := &remHost{fakeHost: &fakeHost{dir: t.TempDir()}}
	h.out = []model.OutputItem{
		{Kind: model.OutUser, Text: "耕地又變回泥土了"},
		{Kind: model.OutTool, Text: "ignored"},
		{Kind: model.OutAssistant, Text: "我來查 plan.rs"},
	}
	e := New()
	if err := e.Activate(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	d := Defect{ID: "d-3", Time: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), Symptom: "耕地鋤好後變回泥土。種子種不下去",
		Cause: "L1 直接原因：排程把耕地與作物分批", Mechanism: "L2 機制：依賴圖是靜態的", WhyPossible: "L3 成因：沒有時間維度",
		Prevention: "L4：新增 grows_into", FixSummary: "新增 add_growth_edges", WhyNotCaught: "bot-sim 沒有隨機刻",
		Files: []string{"planner/src/plan.rs"}, Tags: []string{"structure", "random-tick", "Farm Land"}, Depth: 4, FixKind: "root_fix", Module: "planner"}
	if err := e.ensureKB().Add(d); err != nil {
		t.Fatal(err)
	}
	return e, h, d
}

func TestBuildProposalContent(t *testing.T) {
	_, h, d := remSetup(t)
	r := Reminder{ID: "rm-1", Session: "s-1", Reason: "recurrence", Defect: d.ID,
		Text:     "**根因提醒**　與缺陷知識庫中的舊案例相似：「耕地鋤好後變回泥土。種子種不下去」（根因：x）。上次只修了表面嗎？",
		Findings: []Finding{{File: "a.go", Why: "吞掉例外"}}}
	sess, _ := remSess{h}.Get("s-1")
	p := BuildProposal(r, &d, sess, h.out)
	if p.Goal != RecurrenceGoal || !p.Isolate || p.AutoSendS != 0 {
		t.Fatalf("goal/isolate/autosend wrong: %+v", p)
	}
	if p.Project != "p1" || p.Folder != "C:/repo" {
		t.Fatalf("project/folder not inherited: %q %q", p.Project, p.Folder)
	}
	if p.BranchHint != "fix/structure-random-tick-farm-land" {
		t.Fatalf("branch hint %q", p.BranchHint)
	}
	if !strings.HasPrefix(p.Title, "復發確認：耕地鋤好後變回泥土") {
		t.Fatalf("title %q", p.Title)
	}
	for _, want := range []string{"上次只修了表面嗎", "使用者：耕地又變回泥土了", "agent：我來查 plan.rs", "L1 直接原因", "排程把耕地與作物分批",
		"L2 機制", "L3 成因", "L4 系統性預防", "新增 add_growth_edges", "bot-sim 沒有隨機刻"} {
		if !strings.Contains(p.Handoff.Summary, want) {
			t.Errorf("summary lacks %q:\n%s", want, p.Handoff.Summary)
		}
	}
	if strings.Contains(p.Handoff.Summary, "ignored") {
		t.Error("tool output leaked into summary")
	}
	if len(p.Handoff.Files) != 1 || p.Handoff.Files[0].Path != "planner/src/plan.rs" {
		t.Fatalf("files %+v", p.Handoff.Files)
	}
	if len(p.Handoff.Logs) != 1 || !strings.Contains(p.Handoff.Logs[0], "a.go") {
		t.Fatalf("logs %+v", p.Handoff.Logs)
	}
}

func TestBuildProposalWithoutDefect(t *testing.T) {
	p := BuildProposal(Reminder{Session: "s-1", Reason: "surface_patch", Text: "**根因提醒**　像表面修補"}, nil, model.Session{}, nil)
	if p.Goal != RecurrenceGoal || p.BranchHint != "fix/recurrence-check" || !p.Isolate {
		t.Fatalf("%+v", p)
	}
}

func TestReminderActions(t *testing.T) {
	e, h, d := remSetup(t)
	rem := e.addReminder(Reminder{Time: time.Now(), Session: "s-1", Reason: "recurrence", Defect: d.ID, Text: "x", Question: "上次只修了表面嗎？"})
	if rem.ID == "" {
		t.Fatal("no id")
	}
	ctx := context.Background()
	// 開新 session: proposes through the task API as the source session, never launches by itself.
	if _, err := e.remindAction(ctx, "remind.task", rem.ID); err != nil {
		t.Fatal(err)
	}
	if len(h.props) != 1 || h.from[0] != "s-1" || h.props[0].AutoSendS != 0 {
		t.Fatalf("proposal %+v from %v", h.props, h.from)
	}
	// 送回原 session
	if _, err := e.remindAction(ctx, "remind.send", rem.ID); err != nil {
		t.Fatal(err)
	}
	if len(h.sent) != 1 || !strings.Contains(h.sent[0], "rootcause_record") || !strings.Contains(h.sent[0], "耕地鋤好後變回泥土") {
		t.Fatalf("sent %v", h.sent)
	}
	got, _ := e.findReminder(rem.ID)
	if got.Task != "t-1" || !got.Sent {
		t.Fatalf("state not recorded: %+v", got)
	}
	// 忽略 persists across a restart.
	if _, err := e.remindAction(ctx, "remind.dismiss", rem.ID); err != nil {
		t.Fatal(err)
	}
	if len(e.visibleReminders()) != 0 {
		t.Fatal("dismissed reminder still visible")
	}
	e2 := New()
	if err := e2.Activate(ctx, h); err != nil {
		t.Fatal(err)
	}
	if len(e2.visibleReminders()) != 0 {
		t.Fatal("dismissal not persisted")
	}
	if _, err := e2.remindAction(ctx, "remind.task", "nope"); err == nil {
		t.Fatal("unknown id accepted")
	}
}

func TestOldRemindersCompat(t *testing.T) {
	e, h, d := remSetup(t)
	// reminders.json written by the previous version: no id, no defect, no question.
	old := []map[string]any{{"time": time.Now(), "session": "s-1", "reason": "recurrence",
		"text": "**根因提醒**　 與缺陷知識庫中的舊案例相似：「耕地鋤好後變回泥土。種子種不下去」（根因：L1…）。上次只修了表面嗎？"}}
	b, _ := json.Marshal(old)
	if err := os.WriteFile(filepath.Join(h.dir, "reminders.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	e2 := New()
	if err := e2.Activate(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	vis := e2.visibleReminders()
	if len(vis) != 1 || vis[0].ID == "" || vis[0].Defect != d.ID || vis[0].SessionTitle != "溫室" {
		t.Fatalf("%+v", vis)
	}
	_ = e
}

func TestRecurrenceReminderStoresDefect(t *testing.T) {
	e, _, d := remSetup(t)
	e.remind(e.host, "s-1", "recurrence", Detection{}, " 與缺陷知識庫中的舊案例相似：「x」（根因：y）。上次只修了表面嗎？", d.ID)
	vis := e.visibleReminders()
	if len(vis) != 1 || vis[0].Defect != d.ID || vis[0].Question == "" {
		t.Fatalf("%+v", vis)
	}
}
