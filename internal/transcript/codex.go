package transcript

import (
	"encoding/json"
	"strings"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

type codexParser struct {
	now   core.Clock
	tools map[string]model.OutputItem
}

func newCodexParser(now core.Clock) *codexParser {
	return &codexParser{now: now, tools: map[string]model.OutputItem{}}
}

type codexLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexPayload struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Input     json.RawMessage `json:"input"`
	Action    json.RawMessage `json:"action"`
	CallID    string          `json:"call_id"`
	Output    json.RawMessage `json:"output"`
	Content   []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// codexInjected are synthetic "user" messages codex adds for context.
var codexInjected = []string{"<environment_context", "<user_instructions", "# AGENTS.md", "<user_action", "<turn_aborted", "<permissions"}

func (p *codexParser) ParseLine(line []byte) []model.OutputItem {
	var l codexLine
	if json.Unmarshal(line, &l) != nil {
		return nil
	}
	raw := l.Payload
	if len(raw) == 0 { // legacy: items directly on the line
		raw = line
	} else if l.Type != "response_item" {
		return nil // session_meta, event_msg (duplicates), turn_context
	}
	var pl codexPayload
	if json.Unmarshal(raw, &pl) != nil {
		return nil
	}
	ts := parseTime(l.Timestamp, p.now())
	switch pl.Type {
	case "message":
		var sb strings.Builder
		for _, c := range pl.Content {
			sb.WriteString(c.Text)
		}
		txt := strings.TrimSpace(sb.String())
		if txt == "" {
			return nil
		}
		switch pl.Role {
		case "user":
			for _, pre := range codexInjected {
				if strings.HasPrefix(txt, pre) {
					return nil
				}
			}
			return []model.OutputItem{{Kind: model.OutUser, Time: ts, Text: txt}}
		case "assistant":
			return []model.OutputItem{{Kind: model.OutAssistant, Time: ts, Text: txt}}
		}
	case "function_call", "local_shell_call", "custom_tool_call":
		name, summary := pl.Name, ""
		switch pl.Type {
		case "local_shell_call":
			name = "shell"
			summary = summarizeTool("shell", decodeMap(pl.Action))
		case "custom_tool_call":
			var body string
			_ = json.Unmarshal(pl.Input, &body)
			if name == "apply_patch" {
				summary = summarizePatch(body)
			} else {
				summary = truncate(body, 90)
			}
		default:
			if name == "apply_patch" {
				m := decodeMap(pl.Arguments)
				summary = summarizePatch(str(m, "input", "patch"))
			} else {
				summary = summarizeTool(name, decodeMap(pl.Arguments))
			}
		}
		it := model.OutputItem{ID: model.NewID("o"), Kind: model.OutTool, Time: ts,
			Tool: &model.ToolCall{Name: name, Summary: summary, Status: "running"}}
		if pl.CallID != "" {
			p.tools[pl.CallID] = it
		}
		return []model.OutputItem{it}
	case "function_call_output", "custom_tool_call_output":
		it, ok := p.tools[pl.CallID]
		if !ok {
			return nil
		}
		delete(p.tools, pl.CallID)
		tc := *it.Tool
		tc.Status = "ok"
		if codexFailed(pl.Output) {
			tc.Status = "error"
		}
		it.Tool = &tc
		return []model.OutputItem{it}
	}
	return nil
}

// codexFailed looks for a non-zero exit code in a tool output.
func codexFailed(out json.RawMessage) bool {
	var s string
	if json.Unmarshal(out, &s) == nil {
		var o struct {
			Metadata struct {
				ExitCode *int `json:"exit_code"`
			} `json:"metadata"`
		}
		if json.Unmarshal([]byte(s), &o) == nil && o.Metadata.ExitCode != nil {
			return *o.Metadata.ExitCode != 0
		}
		return strings.HasPrefix(s, "Exit code: ") && !strings.HasPrefix(s, "Exit code: 0")
	}
	return false
}
