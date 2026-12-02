package skills

import (
	"regexp"
	"strings"
)

var scanRules = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"credential", regexp.MustCompile(`(?i)\b(api[_-]?key|secret|token|passw(or)?d|passwd)\b\s*[:=]\s*["']?[A-Za-z0-9_\-./+]{8,}`)},
	{"credential", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`)},
	{"credential", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`)},
	{"credential", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"credential", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`)},
	{"credential", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{"credential", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{15,}\.[A-Za-z0-9_-]{10,}\.`)},
	{"private-path", regexp.MustCompile(`(?i)\b[A-Z]:[\\/]+Users[\\/]+[^\\/\s"']+`)},
	{"private-path", regexp.MustCompile(`(^|[\s"'(=])/Users/[^/\s"']+/`)},
	{"private-path", regexp.MustCompile(`(^|[\s"'(=])/home/[^/\s"']+/`)},
	{"destructive", regexp.MustCompile(`\brm\s+-[a-zA-Z]*([rR][a-zA-Z]*f|f[a-zA-Z]*[rR])`)},
	{"destructive", regexp.MustCompile(`\bgit\s+push\b[^\n]*(--force\b|\s-f\b)`)},
	{"destructive", regexp.MustCompile(`\bgit\s+(reset\s+--hard|clean\s+-[a-z]*f)`)},
	{"destructive", regexp.MustCompile(`(?i)\b(drop\s+(table|database|schema)|truncate\s+table)\b`)},
	{"destructive", regexp.MustCompile(`(?i)\bformat\s+[a-z]:|\bdel\s+/[sq]\b|\bmkfs\b|\bdd\s+if=|Remove-Item\b[^\n]*-Recurse[^\n]*-Force`)},
	{"destructive", regexp.MustCompile(`\bchmod\s+-R\s+777\b|:\(\)\s*\{`)},
	{"destructive", regexp.MustCompile(`(?i)\b(curl|wget)\b[^\n|]*\|\s*(sudo\s+)?(ba|z)?sh\b`)},
}

// Scan applies the safety rules to generated skill text and returns the
// distinct issue kinds found (never the matched text, which may be a secret).
func Scan(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range scanRules {
		if r.re.MatchString(text) && !seen[r.kind] {
			seen[r.kind] = true
			out = append(out, r.kind)
		}
	}
	return out
}

func scanLabel(kind string) string {
	switch kind {
	case "credential":
		return "含有疑似憑證"
	case "private-path":
		return "含有使用者私人路徑"
	case "destructive":
		return "含有破壞性指令"
	}
	return kind
}

// ScanMessage renders issues for the UI.
func ScanMessage(issues []string) string {
	parts := make([]string, len(issues))
	for i, k := range issues {
		parts[i] = scanLabel(k)
	}
	return strings.Join(parts, "、")
}
