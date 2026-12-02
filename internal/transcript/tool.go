package transcript

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// shortPath keeps the last two path segments ("auth/rotate.go").
func shortPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimRight(p, "/")
	parts := strings.Split(p, "/")
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return strings.Join(parts, "/")
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i] + " …"
	}
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func lineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimRight(s, "\n"), "\n") + 1
}

func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func plusMinus(add, del int) string {
	switch {
	case add > 0 && del > 0:
		return fmt.Sprintf("+%d −%d", add, del)
	case add > 0:
		return fmt.Sprintf("+%d", add)
	case del > 0:
		return fmt.Sprintf("−%d", del)
	}
	return ""
}

func join(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " · ")
}

// summarizeTool renders a tool call as one line, e.g. "auth/rotate.go · +38 −12".
func summarizeTool(name string, in map[string]any) string {
	l := strings.ToLower(name)
	path := str(in, "file_path", "filePath", "path", "file", "target_file", "notebook_path")
	switch {
	case l == "multiedit" || l == "multi_edit":
		add, del := 0, 0
		if edits, ok := in["edits"].([]any); ok {
			for _, e := range edits {
				if em, ok := e.(map[string]any); ok {
					add += lineCount(str(em, "new_string", "new_str", "newString"))
					del += lineCount(str(em, "old_string", "old_str", "oldString"))
				}
			}
		}
		return join(shortPath(path), plusMinus(add, del))
	case strings.Contains(l, "edit") || l == "str_replace" || l == "strreplace" || l == "str_replace_editor" || l == "replace":
		return join(shortPath(path), plusMinus(
			lineCount(str(in, "new_string", "new_str", "newString", "replacement")),
			lineCount(str(in, "old_string", "old_str", "oldString"))))
	case l == "write" || l == "write_file" || l == "create_file" || l == "create":
		return join(shortPath(path), plusMinus(lineCount(str(in, "content", "text", "file_text")), 0))
	case l == "read" || l == "read_file" || l == "view" || l == "list_dir" || l == "ls":
		if path == "" {
			path = str(in, "directory", "dir")
		}
		return shortPath(path)
	case l == "bash" || l == "shell" || l == "exec_command" || l == "run_command" || l == "local_shell" || l == "run_terminal_cmd" || l == "powershell":
		if d := str(in, "description"); d != "" && l == "bash" {
			return truncate(d, 90)
		}
		return truncate(commandString(in), 90)
	case l == "grep" || l == "glob" || l == "search" || l == "find" || l == "websearch" || l == "web_search":
		return truncate(str(in, "pattern", "query", "glob", "regex"), 90)
	case l == "webfetch" || l == "web_fetch" || l == "fetch":
		return truncate(str(in, "url"), 90)
	case l == "task" || l == "agent":
		return truncate(str(in, "description", "prompt"), 90)
	case l == "todowrite" || l == "todo_write" || l == "update_plan":
		if t, ok := in["todos"].([]any); ok {
			return fmt.Sprintf("%d 項", len(t))
		}
		if t, ok := in["plan"].([]any); ok {
			return fmt.Sprintf("%d 項", len(t))
		}
	}
	if path != "" {
		return shortPath(path)
	}
	if c := commandString(in); c != "" {
		return truncate(c, 90)
	}
	// first short string value, deterministic by common key order
	for _, k := range []string{"description", "query", "pattern", "url", "name", "prompt", "text", "input"} {
		if v := str(in, k); v != "" {
			return truncate(v, 90)
		}
	}
	return ""
}

func commandString(in map[string]any) string {
	switch v := in["command"].(type) {
	case string:
		return v
	case []any:
		var parts []string
		for _, p := range v {
			if s, ok := p.(string); ok {
				parts = append(parts, s)
			}
		}
		// ["bash","-lc","go test"] -> the script
		if len(parts) >= 3 && (parts[1] == "-lc" || parts[1] == "-c" || strings.EqualFold(parts[1], "/c")) {
			return parts[2]
		}
		return strings.Join(parts, " ")
	}
	return str(in, "cmd", "script")
}

func decodeMap(raw json.RawMessage) map[string]any {
	var m map[string]any
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' { // JSON-encoded string holding JSON (codex/grok arguments)
		var s string
		if json.Unmarshal(raw, &s) == nil {
			_ = json.Unmarshal([]byte(s), &m)
			return m
		}
	}
	_ = json.Unmarshal(raw, &m)
	return m
}

var patchFile = regexp.MustCompile(`(?m)^\*\*\* (?:Update|Add|Delete) File: (.+)$`)

// summarizePatch summarizes a codex apply_patch body.
func summarizePatch(patch string) string {
	files := patchFile.FindAllStringSubmatch(patch, -1)
	add, del := 0, 0
	for _, ln := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(ln, "+++") || strings.HasPrefix(ln, "---") || strings.HasPrefix(ln, "***"):
		case strings.HasPrefix(ln, "+"):
			add++
		case strings.HasPrefix(ln, "-"):
			del++
		}
	}
	switch len(files) {
	case 0:
		return plusMinus(add, del)
	case 1:
		return join(shortPath(strings.TrimSpace(files[0][1])), plusMinus(add, del))
	}
	return join(fmt.Sprintf("%d 個檔案", len(files)), plusMinus(add, del))
}
