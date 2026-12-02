package transcript

import (
	"encoding/json"
	"strings"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

// genericParser handles {"role":"user|assistant","content"|"text":...} JSONL,
// used as a best-effort source for agents without a dedicated parser (agy).
type genericParser struct{ now core.Clock }

func newGenericParser(now core.Clock) *genericParser { return &genericParser{now: now} }

func (p *genericParser) ParseLine(line []byte) []model.OutputItem {
	var l struct {
		Role      string          `json:"role"`
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		Content   json.RawMessage `json:"content"`
		Timestamp string          `json:"timestamp"`
	}
	if json.Unmarshal(line, &l) != nil {
		return nil
	}
	role := l.Role
	if role == "" {
		role = l.Type
	}
	txt := l.Text
	if txt == "" {
		txt = textOf(l.Content)
	}
	txt = strings.TrimSpace(txt)
	if txt == "" {
		return nil
	}
	ts := parseTime(l.Timestamp, p.now())
	switch role {
	case "user", "human":
		return []model.OutputItem{{Kind: model.OutUser, Time: ts, Text: txt}}
	case "assistant", "model", "agent":
		return []model.OutputItem{{Kind: model.OutAssistant, Time: ts, Text: txt}}
	}
	return nil
}
