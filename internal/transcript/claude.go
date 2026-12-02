package transcript

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

type claudeParser struct {
	now   core.Clock
	tools map[string]model.OutputItem // tool_use id -> emitted item (for status updates)
}

func newClaudeParser(now core.Clock) *claudeParser {
	return &claudeParser{now: now, tools: map[string]model.OutputItem{}}
}

type claudeLine struct {
	Type        string `json:"type"`
	IsSidechain bool   `json:"isSidechain"`
	IsMeta      bool   `json:"isMeta"`
	Timestamp   string `json:"timestamp"`
	Message     struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
}

var (
	sysReminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	cmdWrapper  = regexp.MustCompile(`(?s)^<(command-name|command-message|local-command-stdout|local-command-caveat|bash-input|bash-stdout|task-notification)`)
)

func parseTime(s string, fallback time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	return fallback
}

func (p *claudeParser) ParseLine(line []byte) []model.OutputItem {
	if !bytes.Contains(line, []byte(`"type":"user"`)) && !bytes.Contains(line, []byte(`"type":"assistant"`)) {
		return nil
	}
	var l claudeLine
	if json.Unmarshal(line, &l) != nil || l.IsSidechain || l.IsMeta {
		return nil
	}
	if l.Type != "user" && l.Type != "assistant" {
		return nil
	}
	ts := parseTime(l.Timestamp, p.now())
	blocks := p.blocks(l.Message.Content)
	var out []model.OutputItem
	for _, b := range blocks {
		switch {
		case l.Type == "user" && b.Type == "text":
			txt := strings.TrimSpace(sysReminder.ReplaceAllString(b.Text, ""))
			if txt == "" || cmdWrapper.MatchString(txt) || strings.HasPrefix(txt, "Caveat:") {
				continue
			}
			if strings.HasPrefix(txt, "[Request interrupted") {
				out = append(out, model.OutputItem{Kind: model.OutNotice, Time: ts, Text: "已中斷", Source: "claude"})
				continue
			}
			out = append(out, model.OutputItem{Kind: model.OutUser, Time: ts, Text: txt})
		case l.Type == "assistant" && b.Type == "text":
			if strings.TrimSpace(b.Text) != "" {
				out = append(out, model.OutputItem{Kind: model.OutAssistant, Time: ts, Text: b.Text})
			}
		case l.Type == "assistant" && b.Type == "tool_use":
			it := model.OutputItem{
				ID: model.NewID("o"), Kind: model.OutTool, Time: ts,
				Tool: &model.ToolCall{Name: b.Name, Summary: summarizeTool(b.Name, decodeMap(b.Input)), Status: "running"},
			}
			if b.ID != "" {
				p.tools[b.ID] = it
			}
			out = append(out, it)
		case l.Type == "user" && b.Type == "tool_result":
			if it, ok := p.tools[b.ToolUseID]; ok {
				tc := *it.Tool
				tc.Status = "ok"
				if b.IsError {
					tc.Status = "error"
				}
				it.Tool = &tc
				delete(p.tools, b.ToolUseID)
				out = append(out, it)
			}
		}
	}
	return out
}

// blocks normalizes string-or-array message content.
func (p *claudeParser) blocks(raw json.RawMessage) []contentBlock {
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		var s string
		_ = json.Unmarshal(raw, &s)
		return []contentBlock{{Type: "text", Text: s}}
	}
	var bs []contentBlock
	_ = json.Unmarshal(raw, &bs)
	return bs
}
