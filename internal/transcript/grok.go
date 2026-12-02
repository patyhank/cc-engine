package transcript

import (
	"encoding/json"
	"strings"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

// grokParser reads chat_history.jsonl. Entries carry no timestamps, so items
// are stamped with the time they were read.
type grokParser struct {
	now   core.Clock
	tools map[string]model.OutputItem
}

func newGrokParser(now core.Clock) *grokParser {
	return &grokParser{now: now, tools: map[string]model.OutputItem{}}
}

type grokLine struct {
	Type            string          `json:"type"`
	Content         json.RawMessage `json:"content"`
	SyntheticReason string          `json:"synthetic_reason"`
	ToolCallID      string          `json:"tool_call_id"`
	ToolCalls       []struct {
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"tool_calls"`
}

func (p *grokParser) ParseLine(line []byte) []model.OutputItem {
	var l grokLine
	if json.Unmarshal(line, &l) != nil {
		return nil
	}
	ts := p.now()
	switch l.Type {
	case "user":
		if l.SyntheticReason != "" {
			return nil
		}
		txt := strings.TrimSpace(sysReminder.ReplaceAllString(textOf(l.Content), ""))
		if txt == "" {
			return nil
		}
		return []model.OutputItem{{Kind: model.OutUser, Time: ts, Text: txt}}
	case "assistant":
		var out []model.OutputItem
		if txt := strings.TrimSpace(textOf(l.Content)); txt != "" {
			out = append(out, model.OutputItem{Kind: model.OutAssistant, Time: ts, Text: txt})
		}
		for _, tc := range l.ToolCalls {
			it := model.OutputItem{ID: model.NewID("o"), Kind: model.OutTool, Time: ts,
				Tool: &model.ToolCall{Name: tc.Name, Summary: summarizeTool(tc.Name, decodeMap(tc.Arguments)), Status: "running"}}
			p.tools[tc.ID] = it
			out = append(out, it)
		}
		return out
	case "tool_result":
		it, ok := p.tools[l.ToolCallID]
		if !ok {
			return nil
		}
		delete(p.tools, l.ToolCallID)
		tc := *it.Tool
		tc.Status = "ok"
		it.Tool = &tc
		return []model.OutputItem{it}
	}
	return nil
}

// textOf flattens string-or-[{type:text,text}] content.
func textOf(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	var bs []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &bs)
	var sb strings.Builder
	for _, b := range bs {
		sb.WriteString(b.Text)
	}
	return sb.String()
}
