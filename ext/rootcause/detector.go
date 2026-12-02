package rootcause

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Finding is one surface-patch smell found in a diff.
type Finding struct {
	Rule    string `json:"rule"`
	Weight  int    `json:"weight"`
	File    string `json:"file,omitempty"`
	Excerpt string `json:"excerpt,omitempty"`
	Why     string `json:"why"` // zh-TW explanation shown to the user
}

// Detection is the result of analysing a diff.
type Detection struct {
	Findings []Finding `json:"findings"`
	Score    int       `json:"score"`
	Surface  bool      `json:"surface"` // Score >= threshold
}

// DefaultSurfaceThreshold is the score at which a change counts as a likely
// surface patch. One swallowed exception (3) or one skipped test (3) is
// enough; small smells (1 each) need to pile up.
const DefaultSurfaceThreshold = 3

// Rule names.
const (
	RuleSwallow   = "swallow_exception"
	RuleNullGuard = "null_guard"
	RuleRetry     = "retry_or_sleep"
	RuleMagic     = "magic_number"
	RuleTestSkip  = "test_weakened"
	RuleSpecial   = "special_case"
	RuleLogDown   = "log_downgrade"
)

var ruleLabels = map[string]string{
	RuleSwallow:   "吞掉例外",
	RuleNullGuard: "加入空值檢查",
	RuleRetry:     "加入 sleep/retry",
	RuleMagic:     "調整魔術數字",
	RuleTestSkip:  "跳過或放寬測試",
	RuleSpecial:   "針對特定值寫特例",
	RuleLogDown:   "錯誤降級成警告",
}

// RuleLabel returns the zh-TW label of a rule.
func RuleLabel(rule string) string {
	if l, ok := ruleLabels[rule]; ok {
		return l
	}
	return rule
}

type dline struct {
	file string
	kind byte // '+', '-', ' '
	text string
	hunk int
}

// parseDiff reads a unified diff (or a codex-style patch) into lines.
func parseDiff(diff string) []dline {
	var out []dline
	file := ""
	hunk := 0
	for _, raw := range strings.Split(strings.ReplaceAll(diff, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(raw, "+++ "):
			f := strings.TrimSpace(strings.TrimPrefix(raw, "+++ "))
			f = strings.TrimPrefix(f, "b/")
			if f != "/dev/null" {
				file = f
			}
			continue
		case strings.HasPrefix(raw, "--- "), strings.HasPrefix(raw, "diff "), strings.HasPrefix(raw, "index "):
			continue
		case strings.HasPrefix(raw, "*** Update File: "), strings.HasPrefix(raw, "*** Add File: "):
			file = strings.TrimSpace(raw[strings.Index(raw, ": ")+2:])
			continue
		case strings.HasPrefix(raw, "@@"):
			hunk++
			continue
		case strings.HasPrefix(raw, "***"):
			continue
		}
		if raw == "" {
			continue
		}
		switch raw[0] {
		case '+':
			out = append(out, dline{file, '+', raw[1:], hunk})
		case '-':
			out = append(out, dline{file, '-', raw[1:], hunk})
		case ' ':
			out = append(out, dline{file, ' ', raw[1:], hunk})
		}
	}
	return out
}

var (
	reSwallow = []*regexp.Regexp{
		regexp.MustCompile(`(?s)\bcatch\s*(\([^)]*\))?\s*\{\s*(//[^\n]*|/\*.*?\*/)?\s*\}`),
		regexp.MustCompile(`(?s)\bexcept\b[^\n:]*:\s*(#[^\n]*)?\s*\n?\s*(pass|continue|\.\.\.)\b`),
		regexp.MustCompile(`\.catch\(\s*\(?\w*\)?\s*=>\s*(\{\s*\}|null|undefined|\[\]|\(\{\}\))\s*\)`),
		regexp.MustCompile(`(?s)if\s+err\s*!=\s*nil\s*\{\s*(//[^\n]*)?\s*(return\s+nil\s*|continue\s*)?\}`),
		regexp.MustCompile(`^\s*_\s*=\s*err\s*$`),
		regexp.MustCompile(`\|\|\s*true\b`),
		regexp.MustCompile(`(?s)\brescue\b[^\n]*\n\s*(nil|end)\b`),
	}
	reNullGuard = []*regexp.Regexp{
		regexp.MustCompile(`\bif\s*\(?\s*!?[\w.\[\]]+\s*(==|!=|===|!==)\s*(nil|null|undefined|None)\b`),
		regexp.MustCompile(`\w\?\.\w`),
		regexp.MustCompile(`\bif\s+[\w.]+\s+is\s+(not\s+)?None\b`),
		regexp.MustCompile(`\bif\s*\(?\s*![\w.]+\s*\)?\s*\{?\s*return\b`),
		regexp.MustCompile(`\?\?\s*[\w"'\[\{0-9]`),
		regexp.MustCompile(`\bif\s+len\(\w+\)\s*==\s*0\b`),
	}
	reRetry = []*regexp.Regexp{
		regexp.MustCompile(`\btime\.Sleep\(`),
		regexp.MustCompile(`\b(asyncio\.|time\.)?sleep\(`),
		regexp.MustCompile(`\bThread\.sleep\b`),
		regexp.MustCompile(`\bsetTimeout\(`),
		regexp.MustCompile(`(?i)\b(retry|retries|retrying|backoff|maxAttempts)\b`),
	}
	reSkip = []*regexp.Regexp{
		regexp.MustCompile(`\bt\.Skip(f|Now)?\(`),
		regexp.MustCompile(`\b(it|test|describe)\.skip\(`),
		regexp.MustCompile(`\b(xit|xdescribe|xtest)\(`),
		regexp.MustCompile(`@pytest\.mark\.(skip|xfail)`),
		regexp.MustCompile(`@unittest\.skip`),
		regexp.MustCompile(`@(Ignore|Disabled)\b`),
	}
	reAssert     = regexp.MustCompile(`\b(assert\w*|expect\(|require\.\w+|t\.(Error|Errorf|Fatal|Fatalf)\()`)
	reCommentOut = regexp.MustCompile(`^\s*(//|#)\s*(assert\w*|expect\(|require\.|t\.(Error|Fatal))`)
	reCond       = regexp.MustCompile(`\b(if|elif|case|when|else if)\b|\?.*:`)
	reSpecial    = regexp.MustCompile(`(==|===|equals\()\s*["'][0-9a-fA-F-]{8,}["']|(==|===)\s*\d{5,}\b|["'][0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F-]{4,}["']`)
	reNum        = regexp.MustCompile(`\d+(\.\d+)?`)
	reLevel      = regexp.MustCompile(`(?i)\b(errorf?|fatalf?|warn(ing|f)?|info|infof|debug|debugf)\b`)
	reErrWord    = regexp.MustCompile(`(?i)\b(error|errorf|fatal|fatalf)\b`)
	reWarnWord   = regexp.MustCompile(`(?i)\b(warn|warning|warnf|info|infof|debug|debugf)\b`)
	reTestFile   = regexp.MustCompile(`(?i)(_test\.\w+$|\.(test|spec)\.\w+$|(^|/)tests?/|(^|/)test_[^/]*$|(^|/)__tests__/)`)
	reComment    = regexp.MustCompile(`^\s*(//|#|\*|/\*)`)
)

func excerpt(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120]) + "…"
	}
	return s
}

// Detect applies the surface-patch heuristics to a unified diff. threshold <= 0
// means DefaultSurfaceThreshold.
func Detect(diff string, threshold int) Detection {
	if threshold <= 0 {
		threshold = DefaultSurfaceThreshold
	}
	lines := parseDiff(diff)
	var fs []Finding
	add := func(rule string, w int, file, ex, why string) {
		fs = append(fs, Finding{Rule: rule, Weight: w, File: file, Excerpt: excerpt(ex), Why: why})
	}

	// Group consecutive added lines (per file+hunk) into blocks for multi-line patterns.
	type block struct {
		file string
		text string
	}
	var blocks []block
	for i := 0; i < len(lines); {
		if lines[i].kind != '+' {
			i++
			continue
		}
		j := i
		var sb strings.Builder
		for j < len(lines) && lines[j].kind == '+' && lines[j].file == lines[i].file && lines[j].hunk == lines[i].hunk {
			sb.WriteString(lines[j].text)
			sb.WriteByte('\n')
			j++
		}
		blocks = append(blocks, block{lines[i].file, sb.String()})
		i = j
	}

	// Swallowed exceptions (multi-line aware, on added blocks).
	for _, b := range blocks {
		for _, re := range reSwallow {
			if m := re.FindString(b.text); m != "" {
				add(RuleSwallow, 3, b.file, m, "新增了會吞掉錯誤的處理（空的 catch、except: pass、忽略 err），問題只是看不見而不是消失")
				break
			}
		}
		if strings.Contains(b.text, "recover()") && !strings.Contains(b.text, "panic(") {
			add(RuleSwallow, 3, b.file, "recover()", "新增 recover() 但沒有重新拋出或記錄，會掩蓋 panic 的真正原因")
		}
	}

	// Per-line rules.
	nullN, nullFile, nullEx := 0, "", ""
	retryN, retryFile, retryEx := 0, "", ""
	addedAssert, removedAssert := 0, 0
	testFileTouched := false
	for _, l := range lines {
		isTest := reTestFile.MatchString(l.file)
		if l.kind == '-' && isTest && reAssert.MatchString(l.text) && !reComment.MatchString(l.text) {
			removedAssert++
			testFileTouched = true
		}
		if l.kind != '+' {
			continue
		}
		if isTest {
			testFileTouched = true
			if reAssert.MatchString(l.text) && !reCommentOut.MatchString(l.text) {
				addedAssert++
			}
			if reCommentOut.MatchString(l.text) {
				add(RuleTestSkip, 3, l.file, l.text, "把測試的斷言註解掉，等於放棄驗證這個行為")
			}
		}
		for _, re := range reSkip {
			if re.MatchString(l.text) {
				add(RuleTestSkip, 3, l.file, l.text, "新增了跳過測試的標記；測試失敗通常代表要修的是程式，不是測試")
				break
			}
		}
		if reComment.MatchString(l.text) {
			continue
		}
		for _, re := range reNullGuard {
			if re.MatchString(l.text) {
				nullN++
				if nullFile == "" {
					nullFile, nullEx = l.file, l.text
				}
				break
			}
		}
		if !isTest {
			for _, re := range reRetry {
				if re.MatchString(l.text) {
					retryN++
					if retryFile == "" {
						retryFile, retryEx = l.file, l.text
					}
					break
				}
			}
		}
		if reCond.MatchString(l.text) && reSpecial.MatchString(l.text) && !isTest {
			add(RuleSpecial, 2, l.file, l.text, "條件式裡寫死了特定 ID 或特定值，通常代表只是讓這一筆資料不再出錯")
		}
	}
	if testFileTouched && removedAssert > addedAssert {
		add(RuleTestSkip, 3, "", fmt.Sprintf("斷言 -%d / +%d", removedAssert, addedAssert), "測試中的斷言變少了，確認不是為了讓測試通過而放寬")
	}
	if nullN > 0 {
		w := 1
		if nullN >= 3 {
			w = 2
		}
		add(RuleNullGuard, w, nullFile, nullEx, fmt.Sprintf("新增了 %d 處空值/邊界檢查；如果是在症狀發生的位置才補，null 的來源還沒被處理", nullN))
	}
	if retryN > 0 {
		add(RuleRetry, 2, retryFile, retryEx, "新增了 sleep 或 retry；通常是在掩蓋競態、順序或相依問題，而不是解決它")
	}

	// Paired -/+ rules inside one hunk.
	for i := 0; i < len(lines); {
		if lines[i].kind != '-' {
			i++
			continue
		}
		j := i
		for j < len(lines) && lines[j].kind == '-' {
			j++
		}
		k := j
		for k < len(lines) && lines[k].kind == '+' {
			k++
		}
		rem, ins := lines[i:j], lines[j:k]
		for n := 0; n < len(rem) && n < len(ins); n++ {
			o, nw := rem[n].text, ins[n].text
			if o == nw || reComment.MatchString(o) {
				continue
			}
			if reNum.MatchString(o) && reNum.ReplaceAllString(o, "N") == reNum.ReplaceAllString(nw, "N") {
				add(RuleMagic, 1, ins[n].file, o+"  →  "+nw, "只調整了數字（逾時、上限、大小）；先確認為什麼原本的值不夠，而不是把它調到剛好能過")
			}
			if reErrWord.MatchString(o) && reWarnWord.MatchString(nw) &&
				reLevel.ReplaceAllString(o, "L") == reLevel.ReplaceAllString(nw, "L") {
				add(RuleLogDown, 2, ins[n].file, o+"  →  "+nw, "把錯誤等級降成警告/資訊，問題沒有解決，只是變得不顯眼")
			}
		}
		i = k
	}

	d := Detection{Findings: fs}
	if d.Findings == nil {
		d.Findings = []Finding{}
	}
	for _, f := range fs {
		d.Score += f.Weight
	}
	d.Surface = d.Score >= threshold
	sort.SliceStable(d.Findings, func(a, b int) bool { return d.Findings[a].Weight > d.Findings[b].Weight })
	return d
}

// Summary renders "吞掉例外 ×1、加入空值檢查 ×3".
func (d Detection) Summary() string {
	counts := map[string]int{}
	var order []string
	for _, f := range d.Findings {
		if counts[f.Rule] == 0 {
			order = append(order, f.Rule)
		}
		counts[f.Rule]++
	}
	parts := make([]string, 0, len(order))
	for _, r := range order {
		parts = append(parts, fmt.Sprintf("%s ×%d", RuleLabel(r), counts[r]))
	}
	return strings.Join(parts, "、")
}

// signature identifies a set of findings so the same reminder is not repeated.
func (d Detection) signature() string {
	parts := make([]string, 0, len(d.Findings))
	for _, f := range d.Findings {
		parts = append(parts, f.Rule+"|"+f.File+"|"+f.Excerpt)
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}
