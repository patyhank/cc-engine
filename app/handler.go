package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// The ipc.Handler this file implements. internal/ipc (owner: bridge) was not
// written when this was done, so this is the interface assumed, matching
// AGENTS.md "IPC contract":
//
//	type Handler interface {
//		Hook(ctx context.Context, p HookParams) (json.RawMessage, error)
//		MCPTools(ctx context.Context, session string) ([]MCPToolInfo, error)
//		MCPCall(ctx context.Context, session, name string, args json.RawMessage) (MCPResult, error)
//	}
//
// with HookParams{Agent, Event, Session string; Payload json.RawMessage},
// MCPToolInfo{Name, Description string; InputSchema json.RawMessage} and
// MCPResult{Content []MCPContent; IsError bool}. When internal/ipc lands, a
// thin adapter translates its types at the Serve call site.

// HookParams mirrors the "hook" RPC params.
type HookParams struct {
	Agent   string          `json:"agent"`
	Event   string          `json:"event"`
	Session string          `json:"session"`
	Payload json.RawMessage `json:"payload"`
}

// MCPToolInfo mirrors one entry of the "mcp.tools" result.
type MCPToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// MCPContent is one content block of an MCP result.
type MCPContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// MCPResult mirrors the "mcp.call" result.
type MCPResult struct {
	Content []MCPContent `json:"content"`
	IsError bool         `json:"isError"`
}

// Handler serves the relays: hooks become bus events, MCP tools forward to
// tasks / artifacts / extensions.
type Handler struct{ s *Services }

// NewHandler creates the IPC handler over the wired services.
func NewHandler(s *Services) *Handler { return &Handler{s: s} }

// Hook normalizes a hook payload, publishes it on the bus (the session
// manager derives idle/working/blocked from it) and ingests the transcript.
// The result is the optional hook response JSON (always nil here).
func (h *Handler) Hook(ctx context.Context, p HookParams) (json.RawMessage, error) {
	he := normalizeHook(p)
	raw, _ := json.Marshal(he)
	sid := model.ID(p.Session)
	h.s.Bus.Publish(model.Event{Kind: model.EvHook, Session: sid, Source: "hook:" + p.Agent, Data: raw})
	if he.Transcript != "" && sid != "" && h.s.Output != nil {
		switch he.Name {
		case "Stop", "PostToolUse", "UserPromptSubmit", "SessionEnd":
			_ = h.s.Output.Ingest(sid, he.Agent, he.Transcript)
		}
	}
	return nil, nil
}

// normalizeHook maps an agent's hook payload to model.HookEvent.
func normalizeHook(p HookParams) model.HookEvent {
	var f struct {
		SessionID      string `json:"session_id"`
		TranscriptPath string `json:"transcript_path"`
		Cwd            string `json:"cwd"`
		ToolName       string `json:"tool_name"`
		Prompt         string `json:"prompt"`
		Message        string `json:"message"`
	}
	_ = json.Unmarshal(p.Payload, &f)
	raw := p.Payload
	if len(raw) == 0 {
		raw = json.RawMessage("null")
	}
	return model.HookEvent{
		Agent: model.AgentID(p.Agent), Name: p.Event, AgentRef: f.SessionID, Transcript: f.TranscriptPath,
		Cwd: f.Cwd, Tool: f.ToolName, Prompt: f.Prompt, Message: f.Message, Raw: raw,
	}
}

func delegateSchema() json.RawMessage {
	str := map[string]any{"type": "string"}
	b, _ := json.Marshal(map[string]any{
		"type":     "object",
		"required": []string{"title", "goal"},
		"properties": map[string]any{
			"title": str, "goal": str, "doneWhen": str, "agent": str, "model": str,
			"mode":            map[string]any{"type": "string", "enum": []string{"interactive", "headless"}},
			"isolate":         map[string]any{"type": "boolean"},
			"summary":         str,
			"notes":           str,
			"autoSendSeconds": map[string]any{"type": "integer"},
		},
	})
	return b
}

// MCPTools lists the tools offered to a session: delegate plus extensions'.
func (h *Handler) MCPTools(ctx context.Context, session string) ([]MCPToolInfo, error) {
	tools := []MCPToolInfo{{
		Name:        "delegate",
		Description: "Delegate a task to another agent. Shows a handoff card the user can edit before it is sent.",
		InputSchema: delegateSchema(),
	}}
	if h.s.Extensions != nil {
		for _, t := range h.s.Extensions.MCPTools(model.ID(session)) {
			tools = append(tools, MCPToolInfo{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
		}
	}
	return tools, nil
}

// MCPCall runs a tool for a session.
func (h *Handler) MCPCall(ctx context.Context, session, name string, args json.RawMessage) (MCPResult, error) {
	text := func(s string, isErr bool) MCPResult {
		return MCPResult{Content: []MCPContent{{Type: "text", Text: s}}, IsError: isErr}
	}
	if name == "delegate" {
		out, err := h.delegate(ctx, model.ID(session), args)
		if err != nil {
			return text(err.Error(), true), nil
		}
		return text(out, false), nil
	}
	if h.s.Extensions == nil {
		return text("unknown tool "+name, true), nil
	}
	res, err := h.s.Extensions.CallMCP(ctx, model.ID(session), name, args)
	if err != nil {
		return text(err.Error(), true), nil
	}
	switch v := res.(type) {
	case string:
		return text(v, false), nil
	case nil:
		return text("ok", false), nil
	}
	b, _ := json.Marshal(res)
	return text(string(b), false), nil
}

func (h *Handler) delegate(ctx context.Context, from model.ID, args json.RawMessage) (string, error) {
	a, err := decode[struct {
		extapi.Proposal
		Summary string `json:"summary"`
		Notes   string `json:"notes"`
	}](args)
	if err != nil {
		return "", err
	}
	p := a.Proposal
	if p.Title == "" || p.Goal == "" {
		return "", errors.New("title and goal are required")
	}
	if p.Handoff.Summary == "" {
		p.Handoff.Summary = a.Summary
	}
	if p.Handoff.Notes == "" {
		p.Handoff.Notes = a.Notes
	}
	if src, ok := h.s.Sessions.Get(from); ok {
		if p.Project == "" {
			p.Project = src.Project
		}
		if p.Folder == "" {
			p.Folder = src.Folder
		}
	}
	t, err := h.s.Tasks.Propose(ctx, from, p)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("task %s proposed; waiting for the user to confirm", t.ID), nil
}
