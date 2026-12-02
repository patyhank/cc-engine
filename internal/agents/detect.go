package agents

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

type detectInfo struct {
	Path    string
	Version string
}

// expiringWithin is how close to its expiry a login counts as "expiring".
const expiringWithin = 72 * time.Hour

func (s *Service) detectAgent(ctx context.Context, id model.AgentID) detectInfo {
	if v, ok := s.detect.get(id, s.o.Now()); ok {
		return v
	}
	var d detectInfo
	if p, err := s.binPath(id); err == nil {
		d.Path = p
		if res, err := s.probe(ctx, id, "--version"); err == nil {
			d.Version = parseVersion(res.Stdout + "\n" + res.Stderr)
		}
	}
	s.detect.put(id, d, s.o.Now().Add(s.o.DetectTTL))
	return d
}

var versionRe = regexp.MustCompile(`\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?`)

// parseVersion extracts a semantic version from "--version" output.
func parseVersion(out string) string {
	if m := versionRe.FindString(out); m != "" {
		return m
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(line)
}

// loginState asks the CLI itself whether it is logged in. Credential files are
// never read. Cached for LoginTTL.
func (s *Service) loginState(ctx context.Context, id model.AgentID) string {
	if v, ok := s.login.get(id, s.o.Now()); ok {
		return v
	}
	state := LoginUnknown
	if s.detectAgent(ctx, id).Path != "" {
		state = s.probeLogin(ctx, id)
	}
	s.login.put(id, state, s.o.Now().Add(s.o.LoginTTL))
	return state
}

func (s *Service) probeLogin(ctx context.Context, id model.AgentID) string {
	var args []string
	switch id {
	case model.AgentClaude:
		args = []string{"auth", "status", "--json"}
	case model.AgentCodex:
		args = []string{"login", "status"}
	case model.AgentOpenCode:
		args = []string{"auth", "list", "--format", "json"}
	case model.AgentGrok, model.AgentAgy:
		args = []string{"models"} // no status command: the models call reports auth failures
	}
	res, err := s.probe(ctx, id, args...)
	if err != nil {
		return LoginUnknown
	}
	switch id {
	case model.AgentClaude:
		return parseClaudeLogin(res, s.o.Now())
	case model.AgentCodex:
		return parseCodexLogin(res)
	case model.AgentOpenCode:
		return parseOpenCodeLogin(res)
	case model.AgentGrok:
		return parseGrokLogin(res)
	default:
		return parseAgyLogin(res)
	}
}

// parseClaudeLogin reads "claude auth status" JSON: {"loggedIn":bool,"loginExpiresAt":"..."}.
func parseClaudeLogin(res Result, now time.Time) string {
	var st struct {
		LoggedIn       *bool  `json:"loggedIn"`
		LoginExpiresAt string `json:"loginExpiresAt"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &st) != nil || st.LoggedIn == nil {
		return LoginUnknown
	}
	if !*st.LoggedIn {
		return LoginNo
	}
	if t, err := time.Parse(time.RFC3339, st.LoginExpiresAt); err == nil && t.Sub(now) < expiringWithin {
		return LoginExpiring
	}
	return LoginYes
}

// parseCodexLogin reads "codex login status" ("Logged in using ..." / "Not logged in").
func parseCodexLogin(res Result) string {
	txt := strings.ToLower(res.Stdout + " " + res.Stderr)
	switch {
	case strings.Contains(txt, "not logged in"):
		return LoginNo
	case strings.Contains(txt, "logged in") && res.ExitCode == 0:
		return LoginYes
	}
	return LoginUnknown
}

// parseOpenCodeLogin reads "opencode auth list --format json": an array of
// integrations, each with "connections". Only the shape is inspected.
func parseOpenCodeLogin(res Result) string {
	var items []struct {
		Connections []json.RawMessage `json:"connections"`
	}
	if res.ExitCode != 0 || json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &items) != nil {
		return LoginUnknown
	}
	for _, it := range items {
		if len(it.Connections) > 0 {
			return LoginYes
		}
	}
	return LoginNo
}

// parseGrokLogin: "grok models" prints "You are not authenticated." when logged out.
func parseGrokLogin(res Result) string {
	txt := strings.ToLower(res.Stdout + " " + res.Stderr)
	switch {
	case strings.Contains(txt, "not authenticated"), strings.Contains(txt, "grok login"):
		return LoginNo
	case res.ExitCode == 0 && strings.Contains(txt, "available models"):
		return LoginYes
	}
	return LoginUnknown
}

// parseAgyLogin: agy has no status command. Only an explicit auth failure is
// reported; a working model list proves nothing about the login, so "unknown".
func parseAgyLogin(res Result) string {
	txt := strings.ToLower(res.Stdout + " " + res.Stderr)
	for _, k := range []string{"not authenticated", "not logged in", "unauthenticated", "sign in", "please log in"} {
		if strings.Contains(txt, k) {
			return LoginNo
		}
	}
	return LoginUnknown
}

// ---------------------------------------------------------------- models

func (s *Service) fetchModelInfos(ctx context.Context, sp agentSpec) []ModelInfo {
	if s.detectAgent(ctx, sp.id).Path == "" {
		return nil
	}
	var args []string
	switch sp.id {
	case model.AgentCodex:
		args = []string{"debug", "models"}
	case model.AgentOpenCode, model.AgentGrok, model.AgentAgy:
		args = []string{"models"}
	default:
		return nil
	}
	res, err := s.probe(ctx, sp.id, args...)
	if err != nil || res.ExitCode != 0 {
		return nil
	}
	switch sp.id {
	case model.AgentCodex:
		return parseCodexModelInfos(res.Stdout)
	case model.AgentOpenCode:
		return parseLineModelInfos(res.Stdout)
	case model.AgentGrok:
		return parseGrokModelInfos(res.Stdout)
	default:
		return parseAgyModelInfos(res.Stdout)
	}
}

func parseCodexModels(out string) []string { return idsOf(parseCodexModelInfos(out)) }
func parseLineModels(out string) []string  { return idsOf(parseLineModelInfos(out)) }
func parseGrokModels(out string) []string  { return idsOf(parseGrokModelInfos(out)) }
func parseAgyModels(out string) []string   { return idsOf(parseAgyModelInfos(out)) }

// parseCodexModelInfos reads "codex debug models" ({"models":[{"slug","display_name","visibility"}]}), skipping hidden ones.
func parseCodexModelInfos(out string) []ModelInfo {
	var cat struct {
		Models []struct {
			Slug       string `json:"slug"`
			Display    string `json:"display_name"`
			Visibility string `json:"visibility"`
		} `json:"models"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(out)), &cat) != nil {
		return nil
	}
	var r []ModelInfo
	for _, m := range cat.Models {
		if m.Slug != "" && m.Visibility != "hide" {
			label := m.Display
			if label == "" {
				label = m.Slug
			}
			r = append(r, ModelInfo{ID: m.Slug, Label: label, Detail: m.Slug})
		}
	}
	return r
}

// parseLineModelInfos reads "opencode models": one provider/model per line.
func parseLineModelInfos(out string) []ModelInfo {
	var r []ModelInfo
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.ContainsAny(l, " \t") && strings.Contains(l, "/") {
			prov, name, _ := strings.Cut(l, "/")
			r = append(r, ModelInfo{ID: l, Label: name + " · " + prov, Detail: l})
		}
	}
	return r
}

// parseGrokModelInfos reads the "Available models:" block of "grok models"
// (the entry marked "(default)" is flagged):
//
//   - grok-4.7
//   - grok-4.6 (default)
func parseGrokModelInfos(out string) []ModelInfo {
	var r []ModelInfo
	in := false
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(strings.ToLower(t), "available models") {
			in = true
			continue
		}
		if !in || (!strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "*")) {
			continue
		}
		f := strings.Fields(strings.TrimLeft(t, "-* "))
		if len(f) > 0 {
			r = append(r, ModelInfo{ID: f[0], Label: f[0], Default: strings.Contains(t, "(default)")})
		}
	}
	return r
}

// parseAgyModelInfos reads "agy models": "<id>\t<display name>" lines after a banner.
func parseAgyModelInfos(out string) []ModelInfo {
	var r []ModelInfo
	for _, l := range strings.Split(out, "\n") {
		if !strings.Contains(l, "\t") {
			continue
		}
		id, name, _ := strings.Cut(l, "\t")
		if id = strings.TrimSpace(id); id != "" {
			name = strings.TrimSpace(name)
			if name == "" {
				name = id
			}
			r = append(r, ModelInfo{ID: id, Label: name, Detail: id})
		}
	}
	return r
}
