package agents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/patyhank/cc-engine/internal/fsshare"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ModelInfo is one selectable model. ID is the value passed to the agent's
// --model flag (for claude possibly an alias such as "opus"), Label the
// human name ("Claude Opus 5.5"), Detail the exact concrete model id
// ("claude-opus-5-5"). Default marks the one "default model" resolves to.
type ModelInfo struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Detail  string `json:"detail,omitempty"`
	Default bool   `json:"default,omitempty"`
}

// claudeAlias maps a claude alias to its current concrete model.
type claudeAlias struct{ alias, id, label string }

var claudeAliases = []claudeAlias{
	{"opus", "claude-opus-5-5", "Claude Opus 5.5"},
	{"sonnet", "claude-sonnet-5-5", "Claude Sonnet 5.5"},
	{"haiku", "claude-haiku-5-5", "Claude Haiku 5.5"},
	{"fable", "claude-fable-5-2", "Claude Fable 5.2"},
}

// ResolveClaudeModel maps a claude model value (alias, concrete id, optionally
// with a "[1m]" style suffix) to a ModelInfo whose ID is the value itself.
func ResolveClaudeModel(v string) ModelInfo {
	v = strings.TrimSpace(v)
	base, suffix := v, ""
	if i := strings.Index(v, "["); i > 0 && strings.HasSuffix(v, "]") {
		base, suffix = v[:i], v[i:]
	}
	tag := ""
	if suffix != "" {
		tag = " (" + strings.ToUpper(strings.Trim(suffix, "[]")) + ")"
	}
	for _, a := range claudeAliases {
		if strings.EqualFold(base, a.alias) {
			return ModelInfo{ID: v, Label: a.label + tag, Detail: a.id + suffix}
		}
	}
	if strings.HasPrefix(base, "claude-") {
		return ModelInfo{ID: v, Label: friendlyClaudeName(base) + tag, Detail: v}
	}
	return ModelInfo{ID: v, Label: v, Detail: ""}
}

var dateSuffix = regexp.MustCompile(`^\d{8}$`)

// friendlyClaudeName turns "claude-opus-4-1-20250805" into "Claude Opus 4.1".
func friendlyClaudeName(id string) string {
	var words, nums []string
	for _, p := range strings.Split(id, "-") {
		switch {
		case p == "" || dateSuffix.MatchString(p):
		case p[0] >= '0' && p[0] <= '9':
			nums = append(nums, p)
		default:
			words = append(words, strings.ToUpper(p[:1])+p[1:])
		}
	}
	n := strings.Join(words, " ")
	if len(nums) > 0 {
		n += " " + strings.Join(nums, ".")
	}
	return n
}

// claudeModelList builds the claude list: the alias table plus any extra model
// ids found in settings, with the configured default marked (none when settings name none).
func claudeModelList(home, dir string) []ModelInfo {
	var list []ModelInfo
	for _, a := range claudeAliases {
		list = append(list, ModelInfo{ID: a.alias, Label: a.label, Detail: a.id})
	}
	// Without a settings "model" the real default is the account's plan
	// default, which only the running session knows: nothing is marked.
	if def := claudeSettingsModel(home, dir); def != "" {
		return markDefault(list, ResolveClaudeModel(def), def)
	}
	return list
}

// markDefault flags the entry equal to def (by ID or concrete Detail), adding
// it when absent.
func markDefault(list []ModelInfo, resolved ModelInfo, raw string) []ModelInfo {
	for i := range list {
		if list[i].ID == raw || (resolved.Detail != "" && list[i].Detail == resolved.Detail) {
			list[i].Default = true
			return list
		}
	}
	resolved.Default = true
	return append(list, resolved)
}

// claudeSettingsModel reads the "model" key of <dir>/.claude/settings.json,
// then ~/.claude/settings.json (read-only; never credentials).
func claudeSettingsModel(home, dir string) string {
	var paths []string
	if dir != "" {
		paths = append(paths, filepath.Join(dir, ".claude", "settings.json"))
	}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".claude", "settings.json"))
	}
	for _, p := range paths {
		b, err := fsshare.ReadFile(p)
		if err != nil {
			continue
		}
		var st struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(b, &st) == nil && strings.TrimSpace(st.Model) != "" {
			return strings.TrimSpace(st.Model)
		}
	}
	return ""
}

var tomlModel = regexp.MustCompile(`^model\s*=\s*["']([^"']+)["']`)

// codexConfigModel reads the top-level "model" key of ~/.codex/config.toml (or $CODEX_HOME).
func codexConfigModel(home string) string {
	root := os.Getenv("CODEX_HOME")
	if root == "" && home != "" {
		root = filepath.Join(home, ".codex")
	}
	if root == "" {
		return ""
	}
	b, err := fsshare.ReadFile(filepath.Join(root, "config.toml"))
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			break // tables follow the top-level keys
		}
		if m := tomlModel.FindStringSubmatch(l); m != nil {
			return m[1]
		}
	}
	return ""
}

func idsOf(l []ModelInfo) []string {
	r := make([]string, 0, len(l))
	for _, m := range l {
		r = append(r, m.ID)
	}
	return r
}

func infosOf(ids []string) []ModelInfo {
	r := make([]ModelInfo, 0, len(ids))
	for _, id := range ids {
		r = append(r, ModelInfo{ID: id, Label: id})
	}
	return r
}

// ModelList lists the models of an agent with labels and concrete ids, the
// default marked. dir (optional) is the project folder whose
// .claude/settings.json may override claude's default. The CLI part is
// cached; the default is re-read from settings on every call.
func (s *Service) ModelList(ctx context.Context, id model.AgentID, dir string) ([]ModelInfo, error) {
	sp, err := specFor(id)
	if err != nil {
		return nil, err
	}
	home := s.o.UserHome
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if id == model.AgentClaude {
		return claudeModelList(home, dir), nil
	}
	base, ok := s.models.get(id, s.o.Now())
	if !ok {
		base = s.fetchModelInfos(ctx, sp)
		if len(base) == 0 {
			base = infosOf(sp.curated)
		}
		s.models.put(id, base, s.o.Now().Add(s.o.ModelsTTL))
	}
	list := append([]ModelInfo(nil), base...)
	if id == model.AgentCodex {
		if def := codexConfigModel(home); def != "" {
			// The configured model may be hidden from "codex debug models";
			// list it anyway so the default is visible and selectable.
			list = markDefault(list, ModelInfo{ID: def, Label: def, Detail: def}, def)
		}
	}
	return list, nil
}
