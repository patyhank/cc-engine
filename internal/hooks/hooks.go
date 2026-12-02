// Package hooks normalizes hook payloads from each agent into model.HookEvent
// and builds the per-session hook settings injected at launch (no global writes).
//
// OWNER: agent "bridge".
package hooks

import (
	"encoding/json"
	"strings"

	"github.com/patyhank/cc-engine/pkg/model"
)

// Normalized event names (model.HookEvent.Name).
const (
	SessionStart     = "SessionStart"
	UserPromptSubmit = "UserPromptSubmit"
	PreToolUse       = "PreToolUse"
	PostToolUse      = "PostToolUse"
	Notification     = "Notification"
	Stop             = "Stop"
	SessionEnd       = "SessionEnd"
)

// Events lists the normalized events cc-engine subscribes to.
var Events = []string{SessionStart, UserPromptSubmit, PreToolUse, PostToolUse, Notification, Stop, SessionEnd}

// canon maps a lowercased, separator-free event spelling to the normalized
// name. It covers claude/codex/grok (PascalCase, snake_case, camelCase) and
// opencode plugin event types (session.idle, tool.execute.before, ...).
var canon = map[string]string{
	"sessionstart":       SessionStart,
	"sessioncreated":     SessionStart,
	"userpromptsubmit":   UserPromptSubmit,
	"beforesubmitprompt": UserPromptSubmit,
	"pretooluse":         PreToolUse,
	"beforetooluse":      PreToolUse,
	"toolexecutebefore":  PreToolUse,
	"posttooluse":        PostToolUse,
	"posttoolusefailure": PostToolUse,
	"aftertooluse":       PostToolUse,
	"toolexecuteafter":   PostToolUse,
	"notification":       Notification,
	"permissionasked":    Notification,
	"permissionupdated":  Notification,
	"permissionrequest":  Notification,
	"stop":               Stop,
	"stopfailure":        Stop,
	"stopcancelled":      Stop,
	"sessionidle":        Stop,
	"sessionend":         SessionEnd,
	"sessiondeleted":     SessionEnd,
}

// CanonicalEvent returns the normalized name for an agent's event spelling,
// or s unchanged when it is not one of the seven.
func CanonicalEvent(s string) string {
	k := strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(strings.ToLower(s))
	if n, ok := canon[k]; ok {
		return n
	}
	return s
}

// Normalize converts one raw hook payload (stdin JSON of the agent's hook) to
// a HookEvent. event is the name the relay was invoked with; when empty the
// payload's own event field is used. Unknown or malformed payloads still
// produce an event (Raw preserved) so nothing is lost.
func Normalize(agent, event string, raw []byte) model.HookEvent {
	ev := model.HookEvent{Agent: model.AgentID(agent), Raw: rawJSON(raw)}
	var top map[string]json.RawMessage
	_ = json.Unmarshal(raw, &top)
	var props map[string]json.RawMessage // opencode nests fields in "properties"
	if p, ok := top["properties"]; ok {
		_ = json.Unmarshal(p, &props)
	}
	get := func(keys ...string) string {
		for _, m := range []map[string]json.RawMessage{top, props} {
			for _, k := range keys {
				if v, ok := m[k]; ok {
					var s string
					if json.Unmarshal(v, &s) == nil && s != "" {
						return s
					}
				}
			}
		}
		return ""
	}

	name := event
	if name == "" {
		name = get("hook_event_name", "hookEventName", "event", "type")
	}
	ev.Name = CanonicalEvent(name)
	ev.AgentRef = get("session_id", "sessionId", "sessionID", "conversation_id", "conversationId", "thread_id", "threadId", "thread-id", "session-id", "id")
	ev.Transcript = get("transcript_path", "transcriptPath", "transcript")
	ev.Cwd = get("cwd", "workspaceRoot", "workspace_root", "directory")
	ev.Tool = get("tool_name", "toolName", "tool")
	ev.Prompt = get("prompt", "user_prompt", "userPrompt")
	ev.Message = get("message", "notification_message", "last_assistant_message", "lastAssistantMessage", "reason", "stopReason")
	if ev.Name == PreToolUse || ev.Name == PostToolUse {
		if ev.Tool == "" {
			ev.Tool = get("name")
		}
	}
	return ev
}

func rawJSON(raw []byte) json.RawMessage {
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 {
		return json.RawMessage("{}")
	}
	if json.Valid(raw) {
		return json.RawMessage(raw)
	}
	b, _ := json.Marshal(string(raw))
	return b
}
