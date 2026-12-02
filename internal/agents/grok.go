package agents

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/patyhank/cc-engine/internal/fsshare"
	"github.com/patyhank/cc-engine/internal/hooks"
	"github.com/patyhank/cc-engine/pkg/model"
)

// grokHomeSource is the grok home we link from (read-only use).
func (s *Service) grokHomeSource() string {
	if s.o.GrokHome != "" {
		return s.o.GrokHome
	}
	if h := os.Getenv("GROK_HOME"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".grok")
}

// buildGrok launches grok. Grok has no per-session MCP flag: the GROK_CONFIG
// overlay is allowlisted to soft settings and project-level files would dirty
// the repo. The only safe per-session mechanism is a GROK_HOME override, so
// when MCP/hooks are wanted we build an overlay home under RunDir:
//
//   - config.toml: a copy of the user's (not a credential file) plus
//     [mcp_servers.cc-engine];
//   - hooks/: links to the user's hook files plus our cc-engine.json;
//   - every other entry of the real home (auth.json, sessions, ...) is LINKED
//     (symlink, Windows junction for dirs, hardlink for files), never copied,
//     so token refreshes and sessions land in the real home.
//
// ~/.grok itself is never modified. If auth.json cannot be linked the launch
// proceeds without MCP/hooks (no GROK_HOME) rather than hiding the login.
func (s *Service) buildGrok(b *buildIn) error {
	var a []string
	prompt := b.fullPrompt(true)
	prompt = b.withDirsHint(prompt) // grok has no --add-dir equivalent
	if b.headless() {
		format := "streaming-messages-json" // claude-compatible stream with a final "result" line
		if b.Complete {
			format = "json"
		}
		a = []string{b.Bin, "--output-format", format}
		if b.Complete && b.ReadOnly {
			a = append(a, "--permission-mode", "plan")
		}
		if b.Complete && strings.TrimSpace(b.System) != "" {
			a = append(a, "--rules", strings.TrimSpace(b.System))
		}
	} else {
		a = []string{b.Bin}
	}
	if b.Model != "" {
		a = append(a, "-m", b.Model)
	}
	if b.Resume != "" {
		a = append(a, "-r", b.Resume)
	}
	prompt = b.promptWithImages(prompt)
	if b.headless() {
		if b.Dir != "" {
			a = append(a, "--cwd", b.Dir)
		}
		if len(prompt) > maxArgPrompt {
			f, err := b.write("prompt.md", []byte(prompt))
			if err != nil {
				return err
			}
			a = append(a, "--prompt-file", f)
		} else {
			a = append(a, "-p", prompt)
		}
	} else {
		p, _, err := b.argPrompt(prompt)
		if err != nil {
			return err
		}
		if p != "" {
			a = append(a, "--", p)
		}
	}
	b.out.Argv = a

	if b.hasRelay() {
		home, err := s.grokOverlay(b)
		if err != nil {
			s.o.Log.Warn("grok: launching without cc-engine MCP/hooks", "err", err)
		} else {
			b.env("GROK_HOME=" + home)
		}
	}
	return nil
}

// grokOverlay builds the per-session GROK_HOME under RunDir.
func (s *Service) grokOverlay(b *buildIn) (string, error) {
	src := s.grokHomeSource()
	if src == "" {
		return "", errors.New("grok home not found")
	}
	st, err := os.Stat(src)
	if err != nil || !st.IsDir() {
		return "", fmt.Errorf("grok home %s: not a directory", src)
	}
	dst := filepath.Join(b.RunDir, "grok-home")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return "", err
	}
	b.rmDirs = append(b.rmDirs, dst)

	entries, err := os.ReadDir(src) // names only
	if err != nil {
		return "", err
	}
	hadAuth := false
	for _, e := range entries {
		n := e.Name()
		switch {
		case n == "config.toml", n == "hooks", strings.HasSuffix(n, ".lock"):
			continue
		}
		target := filepath.Join(dst, n)
		if err := linkPath(filepath.Join(src, n), target, e.IsDir()); err != nil {
			if n == "auth.json" {
				return "", fmt.Errorf("cannot link auth.json: %w", err)
			}
			s.o.Log.Debug("grok overlay: skipping entry", "name", n, "err", err)
			continue
		}
		b.links = append(b.links, target)
		if n == "auth.json" {
			hadAuth = true
		}
	}
	_ = hadAuth // an absent auth.json just means "not logged in"; the overlay still works

	// hooks/: user hook files linked next to ours.
	hooksDir := filepath.Join(dst, "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return "", err
	}
	if hs, err := os.ReadDir(filepath.Join(src, "hooks")); err == nil {
		for _, e := range hs {
			if e.IsDir() || e.Name() == "cc-engine.json" {
				continue
			}
			t := filepath.Join(hooksDir, e.Name())
			if linkPath(filepath.Join(src, "hooks", e.Name()), t, false) == nil {
				b.links = append(b.links, t)
			}
		}
	}
	hookFile, err := hooks.BuildGrokHooks(b.RelayExe, string(b.Session))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(hooksDir, "cc-engine.json"), hookFile, 0o600); err != nil {
		return "", err
	}

	// config.toml: the user's file (when present) plus our MCP server.
	var cfg []byte
	if data, err := fsshare.ReadFile(filepath.Join(src, "config.toml")); err == nil {
		cfg = data
	}
	if !strings.Contains(string(cfg), "[mcp_servers.cc-engine]") {
		if len(cfg) > 0 && !strings.HasSuffix(string(cfg), "\n") {
			cfg = append(cfg, '\n')
		}
		cfg = append(cfg, grokMCPTable(b.RelayExe, b.Session)...)
	}
	if err := os.WriteFile(filepath.Join(dst, "config.toml"), cfg, 0o600); err != nil {
		return "", err
	}
	return dst, nil
}

func grokMCPTable(exe string, session model.ID) string {
	return "\n[mcp_servers.cc-engine]\ncommand = " + tomlStr(exe) + "\nargs = " + tomlArr(mcpArgs(session)) + "\n"
}
