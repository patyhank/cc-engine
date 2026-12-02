package rootcause

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Actionable reminder cards: persistence, dismiss, "send back to the session"
// and "open a new session" (a delegated task through the normal handoff card).

const maxReminders = 50

// RecurrenceGoal is the goal of the task proposed from a reminder.
const RecurrenceGoal = "確認是否為同一根因復發；若是，做系統性修復（L4），補回歸測試，並以 rootcause_record 更新缺陷記錄"

func (e *Ext) remindersPath() string { return filepath.Join(e.host.Storage(), "reminders.json") }

// loadRemindersLocked reads reminders.json once. Caller holds e.mu.
func (e *Ext) loadRemindersLocked() {
	if e.remLoad || e.host == nil {
		return
	}
	e.remLoad = true
	b, err := os.ReadFile(e.remindersPath())
	if err != nil {
		return
	}
	var rs []Reminder
	if json.Unmarshal(b, &rs) != nil {
		return
	}
	for i := range rs {
		if rs[i].ID == "" { // written before cards had ids
			rs[i].ID = model.NewID("rm")
		}
	}
	e.recent = rs
}

// saveRemindersLocked writes reminders.json atomically. Caller holds e.mu.
func (e *Ext) saveRemindersLocked() {
	if e.host == nil {
		return
	}
	if len(e.recent) > maxReminders {
		e.recent = e.recent[len(e.recent)-maxReminders:]
	}
	b, err := json.MarshalIndent(e.recent, "", " ")
	if err != nil {
		return
	}
	tmp := e.remindersPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		if os.Rename(tmp, e.remindersPath()) != nil {
			_ = os.Remove(tmp)
		}
	}
}

func (e *Ext) addReminder(r Reminder) Reminder {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loadRemindersLocked()
	if r.ID == "" {
		r.ID = model.NewID("rm")
	}
	e.recent = append(e.recent, r)
	e.saveRemindersLocked()
	return r
}

// visibleReminders returns the reminders that were not dismissed, oldest first,
// with session titles filled in and old recurrence reminders linked to their record.
func (e *Ext) visibleReminders() []Reminder {
	e.mu.Lock()
	e.loadRemindersLocked()
	var out []Reminder
	for _, r := range e.recent {
		if !r.Dismissed {
			out = append(out, r)
		}
	}
	e.mu.Unlock()
	kb := e.ensureKB()
	for i := range out {
		if e.host != nil {
			if s, ok := e.host.Sessions().Get(out[i].Session); ok {
				out[i].SessionTitle = s.Title
			}
		}
		if out[i].Defect == "" && kb != nil {
			out[i].Defect = matchDefectInText(kb, out[i].Text)
		}
	}
	return out
}

var oldDefectRe = regexp.MustCompile("「([^」]+)」（根因")

// matchDefectInText links a reminder written before defect ids were stored to
// its record by the quoted symptom ("…" marks the 60-rune clip).
func matchDefectInText(kb *KB, text string) model.ID {
	m := oldDefectRe.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	q := strings.TrimSuffix(m[1], "…")
	all := kb.All()
	for i := len(all) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(all[i].Symptom), q) {
			return all[i].ID
		}
	}
	return ""
}

// Get returns the record with the given id.
func (k *KB) Get(id model.ID) (Defect, bool) {
	for _, d := range k.All() {
		if d.ID == id {
			return d, true
		}
	}
	return Defect{}, false
}

func (e *Ext) updateReminder(id model.ID, fn func(*Reminder)) (Reminder, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loadRemindersLocked()
	for i := range e.recent {
		if e.recent[i].ID == id {
			fn(&e.recent[i])
			e.saveRemindersLocked()
			return e.recent[i], true
		}
	}
	return Reminder{}, false
}

func (e *Ext) findReminder(id model.ID) (Reminder, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loadRemindersLocked()
	for _, r := range e.recent {
		if r.ID == id {
			return r, true
		}
	}
	return Reminder{}, false
}

// remindAction serves remind.dismiss / remind.task / remind.send.
func (e *Ext) remindAction(ctx context.Context, method string, id model.ID) (any, error) {
	rem, ok := e.findReminder(id)
	if !ok {
		return nil, fmt.Errorf("找不到這則提醒")
	}
	if method == "remind.dismiss" {
		e.updateReminder(id, func(r *Reminder) { r.Dismissed = true })
		return map[string]any{"reminders": e.visibleReminders()}, nil
	}
	if e.host == nil {
		return nil, fmt.Errorf("extension not active")
	}
	var def *Defect
	if rem.Defect == "" {
		if kb := e.ensureKB(); kb != nil {
			rem.Defect = matchDefectInText(kb, rem.Text)
		}
	}
	if rem.Defect != "" {
		if kb := e.ensureKB(); kb != nil {
			if d, ok := kb.Get(rem.Defect); ok {
				def = &d
			}
		}
	}
	switch method {
	case "remind.send":
		if err := e.host.Sessions().Send(rem.Session, ReminderPrompt(rem, def), true); err != nil {
			return nil, err
		}
		e.updateReminder(id, func(r *Reminder) { r.Sent = true })
	case "remind.task":
		sess, _ := e.host.Sessions().Get(rem.Session)
		out := e.host.Sessions().Output(rem.Session, 60)
		p := BuildProposal(rem, def, sess, out)
		task, err := e.host.Tasks().Propose(ctx, rem.Session, p)
		if err != nil {
			return nil, err
		}
		e.updateReminder(id, func(r *Reminder) { r.Task = task.ID })
	}
	return map[string]any{"reminders": e.visibleReminders()}, nil
}

// ReminderPrompt is the concise text injected back into the source session.
func ReminderPrompt(r Reminder, d *Defect) string {
	var sb strings.Builder
	sb.WriteString("根因提醒：")
	if d != nil {
		fmt.Fprintf(&sb, "這次的問題與缺陷知識庫的舊案例「%s」相似", clip(d.Symptom, 60))
		if d.Cause != "" {
			fmt.Fprintf(&sb, "（上次根因：%s）", clip(stripLevel(d.Cause), 120))
		}
		sb.WriteString("。請先對照上次的修復，確認是不是同一個根因復發、為什麼上次沒擋住；")
	} else {
		sb.WriteString(clip(plainReminder(r), 160) + " 請先確認這次是不是只修了表面；")
	}
	sb.WriteString("若是，請追到 L4 做系統性修復並補回歸測試，最後用 rootcause_record 更新缺陷記錄。")
	return sb.String()
}

var levelPrefix = regexp.MustCompile(`^L[0-4]\s*[^：:]*[：:]\s*`)

func stripLevel(s string) string { return levelPrefix.ReplaceAllString(strings.TrimSpace(s), "") }

func plainReminder(r Reminder) string {
	t := strings.TrimSpace(strings.ReplaceAll(r.Text, "**", ""))
	return strings.TrimSpace(strings.TrimPrefix(t, "根因提醒"))
}

// BuildProposal turns a reminder (plus its knowledge-base record and the
// source session's recent output) into a delegation proposal. It only proposes:
// the user still confirms on the handoff card and picks agent and model.
func BuildProposal(r Reminder, d *Defect, sess model.Session, out []model.OutputItem) extapi.Proposal {
	title := "確認根因是否復發"
	if d != nil {
		title = "復發確認：" + clip(headlineOf(d.Symptom), 40)
	} else if r.Reason == "surface_patch" {
		title = "確認是否只修了表面"
	}
	var sb strings.Builder
	sb.WriteString("## 提醒\n" + plainReminder(r) + "\n")
	if s := recentSummary(out); s != "" {
		name := sess.Title
		if name == "" {
			name = string(r.Session)
		}
		sb.WriteString("\n## 目前的症狀（來源 session「" + name + "」最近的對話）\n" + s + "\n")
	}
	var files []model.FileRef
	if d != nil {
		sb.WriteString("\n## 舊案：" + clip(headlineOf(d.Symptom), 80) + "\n")
		kind := "止血（只修了症狀）"
		if d.FixKind == "root_fix" {
			kind = "根本修復"
		}
		fmt.Fprintf(&sb, "- 日期：%s　深度：L%d　%s\n", d.Time.Format("2006-01-02"), d.Depth, kind)
		if d.Module != "" {
			sb.WriteString("- 模組：" + d.Module + "\n")
		}
		if len(d.Tags) > 0 {
			sb.WriteString("- 標籤：" + strings.Join(d.Tags, "、") + "\n")
		}
		sec := func(name, v string) {
			if strings.TrimSpace(v) != "" {
				sb.WriteString("\n### " + name + "\n" + strings.TrimSpace(v) + "\n")
			}
		}
		sec("L0 症狀", d.Symptom)
		sec("L1 直接原因", stripLevel(d.Cause))
		sec("L2 機制", stripLevel(d.Mechanism))
		sec("L3 成因", stripLevel(d.WhyPossible))
		sec("L4 系統性預防", stripLevel(d.Prevention))
		sec("上次修了什麼", d.FixSummary)
		sec("為什麼上次沒擋住（可能這次復發的原因）", d.WhyNotCaught)
		if len(d.Siblings) > 0 {
			sec("同類位置", "- "+strings.Join(d.Siblings, "\n- "))
		}
		sec("質疑者結論", d.Skeptic)
		for _, f := range d.Files {
			files = append(files, model.FileRef{Path: f})
		}
	}
	var logs []string
	for _, f := range r.Findings {
		line := f.Why
		if f.File != "" {
			line = f.File + "：" + line
		}
		logs = append(logs, line)
	}
	p := extapi.Proposal{
		Title:      title,
		Goal:       RecurrenceGoal,
		DoneWhen:   "已判定是否為同一根因；若是，已完成 L4 系統性修復與回歸測試，且缺陷記錄已用 rootcause_record 更新",
		Project:    sess.Project,
		Folder:     sess.Folder,
		Agent:      sess.Agent,
		Model:      sess.Model,
		Isolate:    true,
		BranchHint: branchSlug(d, r),
		Handoff:    model.HandoffPacket{Summary: sb.String(), Files: files, Logs: logs},
	}
	return p
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// branchSlug names the worktree branch from the defect's English tags.
func branchSlug(d *Defect, r Reminder) string {
	var parts []string
	if d != nil {
		for _, t := range d.Tags {
			if s := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(t), "-"), "-"); s != "" {
				parts = append(parts, s)
			}
			if len(parts) == 3 {
				break
			}
		}
	}
	if len(parts) == 0 {
		id := string(r.Defect)
		if d != nil {
			id = string(d.ID)
		}
		if s := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(id), "-"), "-"); s != "" {
			parts = append(parts, "recurrence", s)
		} else {
			parts = append(parts, "recurrence-check")
		}
	}
	return "fix/" + strings.Join(parts, "-")
}

// headlineOf is the first sentence of a symptom, for titles.
func headlineOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "。\n；;"); i > 0 {
		s = s[:i]
	}
	return s
}

// recentSummary condenses the tail of a session's output into a short digest.
func recentSummary(out []model.OutputItem) string {
	var lines []string
	for _, it := range out {
		var who string
		switch it.Kind {
		case model.OutUser:
			who = "使用者"
		case model.OutAssistant:
			who = "agent"
		default:
			continue
		}
		if t := clip(strings.Join(strings.Fields(it.Text), " "), 280); t != "" {
			lines = append(lines, "- "+who+"："+t)
		}
	}
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	return strings.Join(lines, "\n")
}
