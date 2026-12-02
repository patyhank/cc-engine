package agents

import (
	"bufio"
	"encoding/json"
	"strings"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Parsed is what ParseOutput extracts from a CLI's JSON output.
type Parsed struct {
	Text     string
	Usage    extapi.Usage
	AgentRef string // the agent's own session id, for resume
	Err      string // an error reported inside the stream
}

type obj = map[string]any

func str(o obj, keys ...string) string {
	for _, k := range keys {
		if s, ok := o[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func num(o obj, keys ...string) int {
	for _, k := range keys {
		if f, ok := o[k].(float64); ok {
			return int(f)
		}
	}
	return 0
}

func sub(o obj, k string) obj {
	m, _ := o[k].(obj)
	return m
}

// objects decodes NDJSON lines, a single JSON object, or a JSON array of objects.
func objects(data string) []obj {
	data = strings.TrimSpace(data)
	if data == "" {
		return nil
	}
	var arr []obj
	if strings.HasPrefix(data, "[") && json.Unmarshal([]byte(data), &arr) == nil {
		return arr
	}
	var one obj
	if strings.HasPrefix(data, "{") && !strings.Contains(data, "\n{") && json.Unmarshal([]byte(data), &one) == nil {
		return []obj{one}
	}
	var out []obj
	sc := bufio.NewScanner(strings.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var o obj
		if json.Unmarshal([]byte(line), &o) == nil {
			out = append(out, o)
		}
	}
	return out
}

// claudeUsage sums claude-style usage (cache tokens count as input).
func claudeUsage(u obj) extapi.Usage {
	return extapi.Usage{
		InputTokens:  num(u, "input_tokens", "inputTokens") + num(u, "cache_read_input_tokens", "cacheReadInputTokens") + num(u, "cache_creation_input_tokens", "cacheCreationInputTokens"),
		OutputTokens: num(u, "output_tokens", "outputTokens"),
	}
}

func textBlocks(msg obj) string {
	var sb strings.Builder
	if blocks, ok := msg["content"].([]any); ok {
		for _, b := range blocks {
			if bo, ok := b.(obj); ok && bo["type"] == "text" {
				sb.WriteString(str(bo, "text"))
			}
		}
	} else if s, ok := msg["content"].(string); ok {
		sb.WriteString(s)
	}
	return sb.String()
}

// ParseOutput extracts the final text and usage from an agent's headless JSON
// output (claude/grok stream-json or json, codex --json, opencode --format
// json, agy stream-json). It is tolerant: unknown lines are skipped, and when
// nothing parses the raw stdout is returned as the text.
func ParseOutput(agent model.AgentID, stdout string) Parsed {
	var p Parsed
	switch agent {
	case model.AgentCodex:
		p = parseCodex(stdout)
	case model.AgentOpenCode:
		p = parseOpenCode(stdout)
	default: // claude, grok, agy share a claude-like envelope
		p = parseClaudeLike(stdout)
	}
	if p.Text == "" && p.Err == "" && len(objects(stdout)) == 0 {
		p.Text = strings.TrimSpace(stdout)
	}
	return p
}

func parseClaudeLike(stdout string) Parsed {
	var p Parsed
	var lastAssistant, deltas string
	for _, o := range objects(stdout) {
		if id := str(o, "session_id", "sessionId"); id != "" {
			p.AgentRef = id
		}
		switch str(o, "type") {
		case "result":
			if t := str(o, "result", "response", "text"); t != "" {
				p.Text = t
			}
			if u := sub(o, "usage"); u != nil {
				p.Usage = claudeUsage(u)
			} else if st := sub(o, "stats"); st != nil { // gemini-style stats
				p.Usage = extapi.Usage{InputTokens: num(st, "input_tokens", "inputTokens"), OutputTokens: num(st, "output_tokens", "outputTokens")}
			}
			if b, _ := o["is_error"].(bool); b {
				p.Err = firstNonEmpty(str(o, "result", "error"), "agent reported an error")
			}
		case "assistant":
			if m := sub(o, "message"); m != nil {
				if t := textBlocks(m); t != "" {
					lastAssistant = t
				}
			}
		case "message": // gemini-style: {"type":"message","role":"assistant","content":"..","delta":true}
			if str(o, "role") == "assistant" {
				c := str(o, "content", "text")
				if d, _ := o["delta"].(bool); d {
					deltas += c
				} else if c != "" {
					lastAssistant, deltas = c, ""
				}
			}
		case "error":
			p.Err = firstNonEmpty(str(o, "message", "error"), p.Err)
		case "end": // grok streaming-json
			if u := sub(o, "usage"); u != nil && p.Usage == (extapi.Usage{}) {
				p.Usage = claudeUsage(u)
			}
		default:
			// grok --output-format json: {"text":"...","sessionId":"...","usage":{...}}
			if str(o, "type") == "" {
				if t := str(o, "text"); t != "" && p.Text == "" {
					p.Text = t
				}
				if u := sub(o, "usage"); u != nil {
					p.Usage = claudeUsage(u)
				}
			}
		}
	}
	if p.Text == "" {
		p.Text = firstNonEmpty(deltas, lastAssistant)
	}
	return p
}

func parseCodex(stdout string) Parsed {
	var p Parsed
	for _, o := range objects(stdout) {
		switch t := str(o, "type"); t {
		case "thread.started":
			p.AgentRef = firstNonEmpty(str(o, "thread_id"), p.AgentRef)
		case "item.completed":
			if it := sub(o, "item"); it != nil && str(it, "type") == "agent_message" {
				p.Text = str(it, "text")
			}
		case "turn.completed":
			if u := sub(o, "usage"); u != nil {
				p.Usage.InputTokens += num(u, "input_tokens")
				p.Usage.OutputTokens += num(u, "output_tokens")
			}
		case "turn.failed":
			if e := sub(o, "error"); e != nil {
				p.Err = firstNonEmpty(str(e, "message"), "turn failed")
			}
		case "error":
			p.Err = firstNonEmpty(str(o, "message"), p.Err)
		default:
			// legacy envelope: {"id":"0","msg":{"type":"agent_message","message":"..."}}
			if m := sub(o, "msg"); m != nil {
				switch str(m, "type") {
				case "agent_message":
					p.Text = firstNonEmpty(str(m, "message"), p.Text)
				case "task_complete":
					p.Text = firstNonEmpty(str(m, "last_agent_message"), p.Text)
				case "token_count":
					if info := sub(m, "info"); info != nil {
						if tu := sub(info, "total_token_usage"); tu != nil {
							p.Usage = extapi.Usage{InputTokens: num(tu, "input_tokens"), OutputTokens: num(tu, "output_tokens")}
						}
					}
				case "error":
					p.Err = firstNonEmpty(str(m, "message"), p.Err)
				}
			}
		}
	}
	return p
}

// parseOpenCode reads "opencode run --format json" events. Text parts since
// the last tool call form the final answer; step_finish carries token counts.
func parseOpenCode(stdout string) Parsed {
	var p Parsed
	var cur strings.Builder
	for _, o := range objects(stdout) {
		p.AgentRef = firstNonEmpty(str(o, "sessionID", "sessionId", "session_id"), p.AgentRef)
		part := sub(o, "part")
		switch str(o, "type") {
		case "text":
			if part != nil {
				cur.WriteString(str(part, "text"))
			} else {
				cur.WriteString(str(o, "text"))
			}
		case "tool_use", "tool":
			cur.Reset()
		case "step_finish":
			if part != nil {
				if tk := sub(part, "tokens"); tk != nil {
					p.Usage.InputTokens += num(tk, "input") + num(sub(tk, "cache"), "read") + num(sub(tk, "cache"), "write")
					p.Usage.OutputTokens += num(tk, "output")
				}
			}
		case "error":
			if e := sub(o, "error"); e != nil {
				p.Err = firstNonEmpty(str(sub(e, "data"), "message"), str(e, "message", "name"), p.Err)
			} else {
				p.Err = firstNonEmpty(str(o, "message"), p.Err)
			}
		}
	}
	p.Text = strings.TrimSpace(cur.String())
	return p
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
