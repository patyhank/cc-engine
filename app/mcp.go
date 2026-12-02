package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/patyhank/cc-engine/internal/mcpconf"
	"github.com/patyhank/cc-engine/pkg/model"
)

// registerMCPBindings adds the mcp.* methods (unified MCP management, backed
// by internal/mcpconf, stored in ~/.cce/mcp.json):
//
//	mcp.list                    -> [Server]
//	mcp.save {server}|Server    -> {ok}
//	mcp.delete {name}|"name"    -> {ok}
//	mcp.candidates              -> [Candidate]  (servers found in the agents' own configs, read-only)
//	mcp.import {names}|[names]  -> {added:[names]}
//	mcp.sessionServers {session}|"id" -> {session, agent, servers:[{name,status,detail,source}]}
func registerMCPBindings(b *Bindings, t map[string]func(context.Context, json.RawMessage) (any, error)) {
	s := b.s
	folders := func() []mcpconf.Folder {
		var out []mcpconf.Folder
		if s.Projects != nil {
			for _, p := range s.Projects.List() {
				for _, f := range p.Folders {
					out = append(out, mcpconf.Folder{Path: f.Path, Project: p.ID})
				}
			}
		}
		return out
	}
	t["mcp.list"] = func(context.Context, json.RawMessage) (any, error) {
		l, err := mcpconf.Open().List()
		if err != nil {
			return nil, err
		}
		return nonNil(l), nil
	}
	t["mcp.save"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		var wrap struct {
			Server *mcpconf.Server `json:"server"`
		}
		_ = json.Unmarshal(raw, &wrap)
		var srv mcpconf.Server
		if wrap.Server != nil {
			srv = *wrap.Server
		} else if err := json.Unmarshal(raw, &srv); err != nil {
			return nil, err
		}
		if err := mcpconf.Open().Save(srv); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}
	t["mcp.delete"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		name := argString(raw, "name")
		if name == "" {
			return nil, errors.New("mcp.delete: name required")
		}
		if err := mcpconf.Open().Delete(name); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}
	t["mcp.candidates"] = func(context.Context, json.RawMessage) (any, error) {
		return nonNil(mcpconf.Open().Candidates(folders())), nil
	}
	t["mcp.import"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		var names []string
		if json.Unmarshal(raw, &names) != nil {
			var a struct {
				Names []string `json:"names"`
			}
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, err
			}
			names = a.Names
		}
		added, err := mcpconf.Open().Import(names, folders())
		if err != nil {
			return nil, err
		}
		return map[string]any{"added": nonNil(added)}, nil
	}
	t["mcp.sessionServers"] = func(_ context.Context, raw json.RawMessage) (any, error) {
		id := model.ID(argString(raw, "session"))
		out := map[string]any{"session": id}
		sess, known := s.Sessions.Get(id)
		if known {
			out["agent"] = sess.Agent
		}
		if entries, ok := mcpconf.SessionEntries(id); ok {
			out["servers"] = entries
			return out, nil
		}
		// Not recorded (launched before this process): what a launch would configure now.
		entries := []mcpconf.SessionEntry{}
		if known {
			for _, sv := range mcpconf.Open().ForSession(sess.Agent, sess.Project) {
				st := mcpconf.StatusConfigured
				if sv.NativeTo(sess.Agent) {
					st = mcpconf.StatusNative
				}
				entries = append(entries, mcpconf.SessionEntry{Name: sv.Name, Status: st, Source: sv.Source})
			}
		}
		out["servers"] = entries
		return out, nil
	}
}

// argString reads a string argument given either bare or as {key: value}.
func argString(raw json.RawMessage, key string) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil {
		if v, ok := m[key]; ok && json.Unmarshal(v, &s) == nil {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
