package acp

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

// Mapper turns session/update notifications into model.OutputItem values for
// the output pane. Items of one streaming message share an ID, so appending
// them to core.Output replaces the previous version in place; tool calls keep
// one ID from tool_call through every tool_call_update. A Mapper is not safe
// for concurrent use (the Session serialises calls).
type Mapper struct {
	Session model.ID
	Now     func() time.Time
	// Root relativises paths in tool summaries.
	Root string
	// Replay maps user_message_chunk (history replayed by session/load).
	// Live turns create the user item themselves, so it stays off.
	Replay bool
	// TerminalOutput returns the captured output of an ACP terminal, shown in
	// the detail of a tool call that embeds it. May be nil.
	TerminalOutput func(id string) string

	lastAssistant string
	seq           int
	cur           stream
	tools         map[string]*toolState
	byTerm        map[string]string // terminal id -> tool call id
}

type stream struct {
	kind  string // "assistant" | "thought" | "user" | ""
	id    model.ID
	msgID string
	text  strings.Builder
}

// Result is what one update produced.
type Result struct {
	Items    []model.OutputItem
	Commands *[]Command
	Mode     *string
	Config   *[]ConfigOption
	Title    *string
	Usage    *model.Usage
}

// ToolData is the Data payload of a tool item (decoded by acp.js).
type ToolData struct {
	ACP       bool       `json:"acp"`
	ID        string     `json:"toolCallId"`
	Kind      string     `json:"kind,omitempty"`
	Title     string     `json:"title,omitempty"`
	Status    string     `json:"status,omitempty"`
	Locations []Location `json:"locations,omitempty"`
	Diffs     []DiffInfo `json:"diffs,omitempty"`
	Terminals []string   `json:"terminals,omitempty"`
	Text      string     `json:"text,omitempty"`
	Input     string     `json:"input,omitempty"`
}

type Location struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

type DiffInfo struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Patch   string `json:"patch,omitempty"`
	New     bool   `json:"new,omitempty"`
}

type toolState struct {
	id        string
	order     int
	kind      string
	name      string
	title     string
	status    string
	locations []Location
	diffs     []DiffInfo
	terminals []string
	text      string
	input     string
}

// NewMapper creates a Mapper for a session.
func NewMapper(session model.ID, root string) *Mapper {
	return &Mapper{Session: session, Root: root, Now: time.Now, tools: map[string]*toolState{}, byTerm: map[string]string{}}
}

func (m *Mapper) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Mapper) newID(kind string) model.ID {
	m.seq++
	return model.ID(fmt.Sprintf("acp-%s-%s%d", m.Session, kind, m.seq))
}

// Break ends the open streaming message (end of a turn, a user message, a
// tool call...), so the next chunk starts a new item.
func (m *Mapper) Break() {
	m.cur = stream{}
}

// ResetTurn forgets the previous turn's final message (call at turn start).
func (m *Mapper) ResetTurn() { m.lastAssistant = "" }

// LastAssistant is the most recent assistant message of the turn (the final
// answer after the last tool call).
func (m *Mapper) LastAssistant() string { return m.lastAssistant }

// User records a user prompt typed in cc-engine and returns its item.
func (m *Mapper) User(text string) model.OutputItem {
	m.Break()
	return model.OutputItem{ID: m.newID("u"), Session: m.Session, Kind: model.OutUser, Time: m.now(), Text: text}
}

// Notice returns a notice item (errors, stop reasons).
func (m *Mapper) Notice(source, text string) model.OutputItem {
	m.Break()
	return model.OutputItem{ID: m.newID("n"), Session: m.Session, Kind: model.OutNotice, Time: m.now(), Source: source, Text: text}
}

// Apply handles the params of one session/update notification.
func (m *Mapper) Apply(params json.RawMessage) Result {
	var n struct {
		Update json.RawMessage `json:"update"`
	}
	if json.Unmarshal(params, &n) != nil {
		return Result{}
	}
	return m.Update(n.Update)
}

// Update handles the "update" object itself.
func (m *Mapper) Update(raw json.RawMessage) Result {
	var h struct {
		Kind string `json:"sessionUpdate"`
	}
	if json.Unmarshal(raw, &h) != nil {
		return Result{}
	}
	switch h.Kind {
	case "agent_message_chunk":
		return m.chunk(raw, "assistant")
	case "agent_thought_chunk":
		return m.chunk(raw, "thought")
	case "user_message_chunk":
		if !m.Replay {
			return Result{}
		}
		return m.chunk(raw, "user")
	case "tool_call", "tool_call_update":
		return m.tool(raw, h.Kind == "tool_call")
	case "plan":
		var p struct {
			Entries []PlanEntry `json:"entries"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return Result{}
		}
		return Result{Items: []model.OutputItem{m.planItem(p.Entries, "")}}
	case "plan_update":
		var p struct {
			Plan struct {
				Type    string      `json:"type"`
				Entries []PlanEntry `json:"entries"`
				Text    string      `json:"text"`
				Content string      `json:"content"`
			} `json:"plan"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return Result{}
		}
		md := p.Plan.Text
		if md == "" {
			md = p.Plan.Content
		}
		return Result{Items: []model.OutputItem{m.planItem(p.Plan.Entries, md)}}
	case "available_commands_update":
		var u struct {
			Commands []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Input       *struct {
					Hint string `json:"hint"`
				} `json:"input"`
			} `json:"availableCommands"`
		}
		if json.Unmarshal(raw, &u) != nil {
			return Result{}
		}
		cs := make([]Command, 0, len(u.Commands))
		for _, c := range u.Commands {
			cmd := Command{Name: c.Name, Description: c.Description}
			if c.Input != nil {
				cmd.Hint = c.Input.Hint
			}
			cs = append(cs, cmd)
		}
		return Result{Commands: &cs}
	case "current_mode_update":
		var u struct {
			ID string `json:"currentModeId"`
		}
		if json.Unmarshal(raw, &u) != nil {
			return Result{}
		}
		return Result{Mode: &u.ID}
	case "config_option_update":
		var u struct {
			Options []ConfigOption `json:"configOptions"`
		}
		if json.Unmarshal(raw, &u) != nil {
			return Result{}
		}
		return Result{Config: &u.Options}
	case "session_info_update":
		var u struct {
			Title *string `json:"title"`
		}
		if json.Unmarshal(raw, &u) != nil || u.Title == nil {
			return Result{}
		}
		return Result{Title: u.Title}
	case "usage_update":
		var u struct {
			Used int64 `json:"used"`
			Size int64 `json:"size"`
			Cost *struct {
				Amount   float64 `json:"amount"`
				Currency string  `json:"currency"`
			} `json:"cost"`
		}
		if json.Unmarshal(raw, &u) != nil {
			return Result{}
		}
		us := model.Usage{Used: u.Used, Size: u.Size}
		if u.Cost != nil {
			us.Cost, us.Currency = u.Cost.Amount, u.Cost.Currency
		}
		return Result{Usage: &us}
	case "notice":
		var u struct {
			Severity    string `json:"severity"`
			Title       string `json:"title"`
			Description string `json:"description"`
		}
		if json.Unmarshal(raw, &u) != nil {
			return Result{}
		}
		text := u.Title
		if u.Description != "" {
			text += "\n\n" + u.Description
		}
		return Result{Items: []model.OutputItem{m.Notice("agent", text)}}
	}
	return Result{}
}

// PlanEntry is one row of a plan update.
type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority,omitempty"`
	Status   string `json:"status"`
}

func (m *Mapper) planItem(entries []PlanEntry, markdown string) model.OutputItem {
	var sb strings.Builder
	sb.WriteString("**計畫**\n\n")
	if markdown != "" && len(entries) == 0 {
		sb.WriteString(markdown)
	}
	for _, e := range entries {
		switch e.Status {
		case "completed":
			sb.WriteString("- [x] ")
		case "in_progress":
			sb.WriteString("- [ ] ⏵ ")
		default:
			sb.WriteString("- [ ] ")
		}
		sb.WriteString(e.Content + "\n")
	}
	data, _ := json.Marshal(map[string]any{"plan": entries})
	return model.OutputItem{
		ID: model.ID(fmt.Sprintf("acp-%s-plan", m.Session)), Session: m.Session, Kind: model.OutNotice,
		Time: m.now(), Source: "plan", Text: strings.TrimRight(sb.String(), "\n"), Data: data,
	}
}

// ---------------------------------------------------------------- chunks

func blockText(raw json.RawMessage) string {
	var b ContentBlock
	if json.Unmarshal(raw, &b) != nil {
		return ""
	}
	switch b.Type {
	case "text":
		return b.Text
	case "image":
		return "\n*[圖片 " + b.MimeType + "]*\n"
	case "audio":
		return "\n*[音訊]*\n"
	case "resource_link":
		name := b.Title
		if name == "" {
			name = b.Name
		}
		if name == "" {
			name = b.URI
		}
		return "[" + name + "](" + b.URI + ")"
	case "resource":
		var r struct {
			Text string `json:"text"`
			URI  string `json:"uri"`
		}
		if json.Unmarshal(b.Resource, &r) == nil {
			if r.Text != "" {
				return r.Text
			}
			return r.URI
		}
	}
	return ""
}

func (m *Mapper) chunk(raw json.RawMessage, kind string) Result {
	var c struct {
		Content   json.RawMessage `json:"content"`
		MessageID string          `json:"messageId"`
	}
	if json.Unmarshal(raw, &c) != nil {
		return Result{}
	}
	text := blockText(c.Content)
	if text == "" {
		return Result{}
	}
	if m.cur.kind != kind || (c.MessageID != "" && m.cur.msgID != "" && c.MessageID != m.cur.msgID) {
		prefix := map[string]string{"assistant": "m", "thought": "k", "user": "u"}[kind]
		m.cur = stream{kind: kind, id: m.newID(prefix), msgID: c.MessageID}
	} else if m.cur.msgID == "" {
		m.cur.msgID = c.MessageID
	}
	m.cur.text.WriteString(text)
	if kind == "assistant" {
		m.lastAssistant = m.cur.text.String()
	}
	it := model.OutputItem{ID: m.cur.id, Session: m.Session, Time: m.now(), Text: m.cur.text.String()}
	switch kind {
	case "assistant":
		it.Kind = model.OutAssistant
	case "user":
		it.Kind = model.OutUser
	default:
		it.Kind, it.Source = model.OutNotice, "thought"
		it.Data = json.RawMessage(`{"thought":true}`)
	}
	return Result{Items: []model.OutputItem{it}}
}

// ---------------------------------------------------------------- tools

type rawToolContent struct {
	Type       string          `json:"type"`
	Content    json.RawMessage `json:"content"`
	Path       string          `json:"path"`
	OldText    *string         `json:"oldText"`
	NewText    string          `json:"newText"`
	TerminalID string          `json:"terminalId"`
}

func (m *Mapper) tool(raw json.RawMessage, isNew bool) Result {
	var u struct {
		ID        string           `json:"toolCallId"`
		Title     *string          `json:"title"`
		Name      *string          `json:"name"`
		Kind      *string          `json:"kind"`
		Status    *string          `json:"status"`
		Content   *json.RawMessage `json:"content"`
		Locations *[]Location      `json:"locations"`
		RawInput  json.RawMessage  `json:"rawInput"`
	}
	if json.Unmarshal(raw, &u) != nil || u.ID == "" {
		return Result{}
	}
	m.Break()
	t := m.tools[u.ID]
	if t == nil {
		m.seq++
		t = &toolState{id: u.ID, order: m.seq, status: "pending", kind: "other"}
		m.tools[u.ID] = t
	}
	if u.Title != nil {
		t.title = *u.Title
	}
	if u.Name != nil {
		t.name = *u.Name
	}
	if u.Kind != nil && *u.Kind != "" {
		t.kind = *u.Kind
	}
	if u.Status != nil && *u.Status != "" {
		t.status = *u.Status
	}
	if u.Locations != nil {
		t.locations = *u.Locations
	}
	if len(u.RawInput) > 0 && string(u.RawInput) != "null" {
		t.input = trunc(string(u.RawInput), 2000)
	}
	if u.Content != nil {
		var cs []rawToolContent
		if json.Unmarshal(*u.Content, &cs) == nil {
			t.diffs, t.terminals, t.text = nil, nil, ""
			var texts []string
			for _, c := range cs {
				switch c.Type {
				case "diff":
					t.diffs = append(t.diffs, diffInfo(c.Path, c.OldText, c.NewText))
				case "terminal":
					t.terminals = append(t.terminals, c.TerminalID)
					m.byTerm[c.TerminalID] = t.id
				case "content":
					if s := blockText(c.Content); s != "" {
						texts = append(texts, s)
					}
				}
			}
			t.text = trunc(strings.Join(texts, "\n"), 8000)
		}
	}
	_ = isNew
	return Result{Items: []model.OutputItem{m.toolItem(t)}}
}

// Touch re-emits the tool item that embeds terminal id (its output changed).
func (m *Mapper) Touch(terminalID string) []model.OutputItem {
	if t := m.tools[m.byTerm[terminalID]]; t != nil {
		return []model.OutputItem{m.toolItem(t)}
	}
	return nil
}

var kindName = map[string]string{
	"read": "read", "edit": "edit", "delete": "delete", "move": "move", "search": "grep",
	"execute": "bash", "think": "think", "fetch": "fetch", "switch_mode": "mode",
}

func (m *Mapper) toolItem(t *toolState) model.OutputItem {
	name := kindName[t.kind]
	if name == "" {
		name = t.name
	}
	if name == "" {
		name = "tool"
	}
	status := "running"
	switch t.status {
	case "completed":
		status = "ok"
	case "failed":
		status = "error"
	}
	d := ToolData{ACP: true, ID: t.id, Kind: t.kind, Title: t.title, Status: t.status, Locations: t.locations,
		Diffs: t.diffs, Terminals: t.terminals, Text: t.text, Input: t.input}
	if m.TerminalOutput != nil && len(t.terminals) > 0 {
		var parts []string
		for _, id := range t.terminals {
			if s := m.TerminalOutput(id); s != "" {
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			d.Text = tail(strings.Join(parts, "\n"), 8000)
		}
	}
	data, _ := json.Marshal(d)
	return model.OutputItem{
		ID: model.ID(fmt.Sprintf("acp-%s-t-%s", m.Session, t.id)), Session: m.Session, Kind: model.OutTool,
		Time: m.now(), Tool: &model.ToolCall{Name: name, Summary: m.summary(t), Status: status}, Data: data,
	}
}

func (m *Mapper) rel(p string) string {
	if m.Root != "" && filepath.IsAbs(p) {
		if r, err := filepath.Rel(m.Root, p); err == nil && !strings.HasPrefix(r, "..") {
			p = r
		}
	}
	return filepath.ToSlash(p)
}

func (m *Mapper) summary(t *toolState) string {
	if len(t.diffs) > 0 {
		a, r := 0, 0
		for _, d := range t.diffs {
			a += d.Added
			r += d.Removed
		}
		head := m.rel(t.diffs[0].Path)
		if len(t.diffs) > 1 {
			head += fmt.Sprintf(" 等 %d 個檔案", len(t.diffs))
		}
		return fmt.Sprintf("%s · +%d −%d", head, a, r)
	}
	switch t.kind {
	case "read", "edit", "delete", "move":
		if len(t.locations) > 0 {
			l := t.locations[0]
			s := m.rel(l.Path)
			if l.Line > 0 {
				s += fmt.Sprintf(":%d", l.Line)
			}
			return s
		}
	}
	return t.title
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for len(s) > 0 && s[0]&0xC0 == 0x80 {
		s = s[1:]
	}
	return "…" + s
}

// ---------------------------------------------------------------- diff

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
}

// diffInfo counts added/removed lines (common prefix/suffix trimmed, LCS on
// the rest when small) and renders a compact patch.
func diffInfo(path string, old *string, text string) DiffInfo {
	d := DiffInfo{Path: path}
	nl := splitLines(text)
	if old == nil {
		d.New, d.Added = true, len(nl)
		d.Patch = patchOf(nil, nl, 0, 0, nl, nil)
		return d
	}
	ol := splitLines(*old)
	p := 0
	for p < len(ol) && p < len(nl) && ol[p] == nl[p] {
		p++
	}
	s := 0
	for s < len(ol)-p && s < len(nl)-p && ol[len(ol)-1-s] == nl[len(nl)-1-s] {
		s++
	}
	oMid, nMid := ol[p:len(ol)-s], nl[p:len(nl)-s]
	common := 0
	if len(oMid)*len(nMid) <= 4_000_000 {
		common = lcs(oMid, nMid)
	}
	d.Added, d.Removed = len(nMid)-common, len(oMid)-common
	d.Patch = patchOf(ol, nl, p, s, nMid, oMid)
	return d
}

func lcs(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			switch {
			case a[i-1] == b[j-1]:
				cur[j] = prev[j-1] + 1
			case prev[j] >= cur[j-1]:
				cur[j] = prev[j]
			default:
				cur[j] = cur[j-1]
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// patchOf renders context (3 lines), removed (-) and added (+) lines of the
// changed middle, capped at 120 lines.
func patchOf(ol, nl []string, p, s int, nMid, oMid []string) string {
	var out []string
	from := p - 3
	if from < 0 {
		from = 0
	}
	for i := from; i < p && i < len(nl); i++ {
		out = append(out, " "+nl[i])
	}
	for _, l := range oMid {
		out = append(out, "-"+l)
	}
	for _, l := range nMid {
		out = append(out, "+"+l)
	}
	for i := len(nl) - s; i < len(nl) && i < len(nl)-s+3; i++ {
		if i >= 0 {
			out = append(out, " "+nl[i])
		}
	}
	if len(out) > 120 {
		more := len(out) - 120
		out = append(out[:120], fmt.Sprintf("… 還有 %d 行", more))
	}
	return strings.Join(out, "\n")
}
