package mcpconf

import (
	"encoding/json"
	"sort"
	"strings"
)

// Per-agent config fragments for a launch. They are pure functions so each
// builder (and its tests) can use them without touching disk.

// ClaudeEntry is the server's entry in a claude --mcp-config file.
func ClaudeEntry(s Server) map[string]any {
	switch s.Transport {
	case TransportHTTP, TransportSSE:
		m := map[string]any{"type": s.Transport, "url": s.URL}
		if len(s.Headers) > 0 {
			m["headers"] = s.Headers
		}
		return m
	}
	m := map[string]any{"type": "stdio", "command": s.Command, "args": nonNilArgs(s.Args)}
	if len(s.Env) > 0 {
		m["env"] = s.Env
	}
	return m
}

// OpenCodeEntry is the server's entry in opencode's "mcp" config block.
func OpenCodeEntry(s Server) map[string]any {
	switch s.Transport {
	case TransportHTTP, TransportSSE:
		m := map[string]any{"type": "remote", "url": s.URL, "enabled": true}
		if len(s.Headers) > 0 {
			m["headers"] = s.Headers
		}
		return m
	}
	m := map[string]any{"type": "local", "enabled": true, "command": append([]string{s.Command}, s.Args...)}
	if len(s.Env) > 0 {
		m["environment"] = s.Env
	}
	return m
}

// CodexOverrides returns the "-c" argument pairs (key=value, TOML values) that
// define the server for one codex invocation. SSE is unsupported by codex: ok
// is false then.
func CodexOverrides(s Server) (args []string, ok bool) {
	p := "mcp_servers." + tomlKey(s.Name) + "."
	add := func(k, v string) { args = append(args, "-c", p+k+"="+v) }
	switch s.Transport {
	case TransportHTTP:
		add("url", tomlString(s.URL))
		if len(s.Headers) > 0 {
			add("http_headers", tomlInline(s.Headers))
		}
	case TransportSSE:
		return nil, false
	default:
		add("command", tomlString(s.Command))
		add("args", tomlArray(nonNilArgs(s.Args)))
		if len(s.Env) > 0 {
			add("env", tomlInline(s.Env))
		}
	}
	return args, true
}

func nonNilArgs(a []string) []string {
	if a == nil {
		return []string{}
	}
	return a
}

// tomlString: JSON strings are valid TOML basic strings.
func tomlString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func tomlArray(a []string) string {
	b, _ := json.Marshal(a)
	return string(b)
}

func tomlKey(k string) string {
	bare := k != ""
	for _, r := range k {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			bare = false
		}
	}
	if bare {
		return k
	}
	return tomlString(k)
}

func tomlInline(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = tomlKey(k) + " = " + tomlString(m[k])
	}
	return "{" + strings.Join(parts, ", ") + "}"
}
