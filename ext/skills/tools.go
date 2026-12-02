package skills

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

func (e *Ext) tools() []extapi.MCPTool {
	return []extapi.MCPTool{
		{
			Name:        "feedback",
			Description: "回報某個 skill 這次是否有幫助（影響分數、反思修訂與封存）。",
			InputSchema: json.RawMessage(`{"type":"object","required":["name","helpful"],"properties":{"name":{"type":"string"},"helpful":{"type":"boolean"},"note":{"type":"string"}}}`),
			Handle: func(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
				var a struct {
					Name    string `json:"name"`
					Helpful bool   `json:"helpful"`
					Note    string `json:"note"`
				}
				if err := json.Unmarshal(in, &a); err != nil {
					return nil, err
				}
				return e.Feedback(caller, a.Name, a.Helpful, a.Note)
			},
		},
		{
			Name:        "propose",
			Description: "提議一個新的 skill 候選（非顯而易見、可重複、已驗證成功的流程）。依設定進入審核佇列或直接上線。",
			InputSchema: json.RawMessage(`{"type":"object","required":["name","description","body"],"properties":{"name":{"type":"string","description":"lowercase-kebab-case"},"description":{"type":"string"},"body":{"type":"string","description":"SKILL.md body without frontmatter"},"evidence":{"type":"array","items":{"type":"string"}}}}`),
			Handle: func(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
				var a struct {
					Name        string   `json:"name"`
					Description string   `json:"description"`
					Body        string   `json:"body"`
					Evidence    []string `json:"evidence"`
				}
				if err := json.Unmarshal(in, &a); err != nil {
					return nil, err
				}
				c := Candidate{Kind: KindNew, Name: a.Name, Description: a.Description, Body: a.Body}
				if len(a.Evidence) == 0 {
					a.Evidence = []string{"(proposed by agent)"}
				}
				for _, s := range a.Evidence {
					c.Evidence = append(c.Evidence, Evidence{Session: caller, Snippet: clip(s, 400), Time: e.now()})
				}
				st, promoted, err := e.submit(c)
				if err != nil {
					return nil, err
				}
				return map[string]any{"id": st.ID, "status": st.Status, "promoted": promoted}, nil
			},
		},
		{
			Name:        "plugin_dir",
			Description: "回傳 skills 外掛目錄（claude --plugin-dir 用）與目前上線的 skill 數量。",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
			Handle: func(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
				dir, n, err := e.PluginDir()
				return map[string]any{"dir": dir, "skills": n}, err
			},
		},
	}
}

// Feedback records an agent's rating of a live skill.
func (e *Ext) Feedback(session model.ID, name string, helpful bool, note string) (map[string]any, error) {
	if e.lib == nil || !e.hasSkill(name) {
		return nil, fmt.Errorf("skill %q not found", name)
	}
	typ := UseUnhelpful
	if helpful {
		typ = UseHelpful
	}
	if err := e.lib.RecordUsage(UsageEvent{Skill: name, Session: session, Type: typ, Note: clip(note, 300)}); err != nil {
		return nil, err
	}
	s := e.Stats()[name]
	e.post("stats")
	return map[string]any{"ok": true, "score": s.Score}, nil
}

// HandleView implements extapi.ViewHandler (cce.Call "ext.call" from the panel).
func (e *Ext) HandleView(ctx context.Context, _ extapi.Host, view, method string, args json.RawMessage) (any, error) {
	return e.HandlePanel(ctx, view, method, args)
}

// HandlePanel serves the panel page.
func (e *Ext) HandlePanel(ctx context.Context, view, method string, args json.RawMessage) (any, error) {
	var a struct {
		ID      model.ID `json:"id"`
		Name    string   `json:"name"`
		Version int      `json:"version"`
		Reason  string   `json:"reason"`
		Edit    *Edit    `json:"edit"`
	}
	_ = json.Unmarshal(args, &a)
	changed := func(err error) (any, error) {
		if err == nil {
			e.published()
		}
		return map[string]any{"ok": err == nil}, err
	}
	switch method {
	case "state":
		pending := e.lib.Candidates(StatusPending)
		dir, n, _ := e.PluginDir()
		return map[string]any{
			"candidates": pending, "library": e.lib.Skills(), "archived": e.lib.Archived(),
			"stats": e.Stats(), "overlaps": e.Overlaps(0.6), "queue": len(e.lib.Queue()),
			"settings": e.settings(), "tokens": e.TokenInfo(), "pluginDir": dir, "liveSkills": n,
		}, nil
	case "content":
		return e.lib.Content(a.Name)
	case "adopt":
		_, err := e.lib.Adopt(a.ID, a.Edit, "user")
		return changed(err)
	case "reject":
		return changed(e.lib.Reject(a.ID, a.Reason, "user"))
	case "rollback":
		_, err := e.lib.Rollback(a.Name, a.Version)
		return changed(err)
	case "archive":
		return changed(e.lib.Archive(a.Name, "手動封存"))
	case "restore":
		return changed(e.lib.Restore(a.Name))
	case "distill":
		n, err := e.Distill(ctx)
		return map[string]any{"created": n}, err
	case "reflect":
		n, err := e.Reflect(ctx)
		return map[string]any{"created": n}, err
	case "archiveStale":
		names, err := e.ArchiveStale()
		return map[string]any{"archived": names}, err
	}
	return nil, fmt.Errorf("unknown method %q", method)
}
