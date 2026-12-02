// Package paths centralizes cc-engine's own directories (~/.cce/...). Nothing
// here points into an agent's config directory: cc-engine is zero-footprint.
package paths

import (
	"os"
	"path/filepath"
)

// Home is ~/.cce, or $CCE_HOME when set (tests).
func Home() string {
	if h := os.Getenv("CCE_HOME"); h != "" {
		return h
	}
	d, err := os.UserHomeDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, ".cce")
}

func ensure(p string) string { _ = os.MkdirAll(p, 0o755); return p }

func Inbox() string                     { return filepath.Join(ensure(Home()), "inbox.jsonl") }
func RunDir(session string) string      { return ensure(filepath.Join(Home(), "run", session)) }
func Attachments(session string) string { return ensure(filepath.Join(Home(), "attachments", session)) }
func Artifacts() string                 { return ensure(filepath.Join(Home(), "artifacts")) }
func Tasks() string                     { return ensure(filepath.Join(Home(), "tasks")) }
func Ext(id string) string              { return ensure(filepath.Join(Home(), "ext", id)) }
func Worktrees(repoName string) string  { return ensure(filepath.Join(Home(), "wt", repoName)) }
func Logs() string                      { return ensure(filepath.Join(Home(), "logs")) }
func Config() string                    { return filepath.Join(ensure(Home()), "config.toml") }
