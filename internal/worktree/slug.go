package worktree

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"
)

var prefixes = map[string]string{
	"fix": "fix", "bug": "fix", "bugfix": "fix", "hotfix": "fix",
	"feat": "feat", "feature": "feat", "add": "feat",
	"refactor": "refactor", "perf": "perf", "docs": "docs", "doc": "docs",
	"test": "test", "tests": "test", "chore": "chore",
}

var cjkPrefixes = []struct{ kw, prefix string }{
	{"重構", "refactor"}, {"重构", "refactor"},
	{"效能", "perf"}, {"性能", "perf"}, {"優化", "perf"},
	{"文件", "docs"}, {"文檔", "docs"},
	{"測試", "test"}, {"测试", "test"},
	{"修復", "fix"}, {"修正", "fix"}, {"修理", "fix"}, {"修", "fix"}, {"錯誤", "fix"}, {"bug", "fix"},
	{"新增", "feat"}, {"功能", "feat"}, {"實作", "feat"},
	{"雜項", "chore"},
}

const maxSlugWords = 6

// asciiWords splits s into lowercase [a-z0-9] words, dropping everything else
// (including CJK characters).
func asciiWords(s string) []string {
	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, cur.String())
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return words
}

// Slug derives a branch name such as "fix/concurrent-logout" from a task
// title. Titles are often Chinese, so the agent may supply hint, an English
// slug or phrase. The hint wins when it contains ASCII words; otherwise ASCII
// words of the title are used. With neither, it falls back to
// "<prefix>/<yyyymmdd>-<6 hex>" where prefix is "task" unless a keyword
// implies another.
func Slug(title, hint string) string { return slugAt(time.Now(), title, hint) }

func slugAt(now time.Time, title, hint string) string {
	words := asciiWords(hint)
	if len(words) == 0 {
		words = asciiWords(title)
	}
	prefix := ""
	// Prefix inference: leading word first, then any hint word, then CJK keywords.
	if len(words) > 0 {
		if p, ok := prefixes[words[0]]; ok {
			prefix = p
			words = words[1:]
		}
	}
	if prefix == "" {
		for _, w := range asciiWords(hint) {
			if p, ok := prefixes[w]; ok {
				prefix = p
				break
			}
		}
	}
	if prefix == "" {
		low := strings.ToLower(title)
		for _, c := range cjkPrefixes {
			if strings.Contains(low, c.kw) {
				prefix = c.prefix
				break
			}
		}
	}
	if len(words) > maxSlugWords {
		words = words[:maxSlugWords]
	}
	if len(words) == 0 {
		if prefix == "" {
			prefix = "task"
		}
		b := make([]byte, 3)
		_, _ = rand.Read(b)
		return prefix + "/" + now.Format("20060102") + "-" + hex.EncodeToString(b)
	}
	if prefix == "" {
		prefix = "task"
	}
	name := strings.Join(words, "-")
	if len(name) > 48 {
		name = strings.Trim(name[:48], "-")
	}
	return prefix + "/" + name
}

// dirName turns a branch name into a directory-safe worktree name.
func dirName(branch string) string {
	return strings.NewReplacer("/", "-", "\\", "-", ":", "-").Replace(branch)
}
