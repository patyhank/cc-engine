package skills

import "strings"

// LineDiff renders a compact line diff (+/-/space prefixes); long unchanged
// runs collapse to "…".
func LineDiff(a, b string) string {
	x, y := splitLines(a), splitLines(b)
	n, m := len(x), len(y)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	type ln struct {
		k byte
		s string
	}
	var ls []ln
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case x[i] == y[j]:
			ls = append(ls, ln{' ', x[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			ls = append(ls, ln{'-', x[i]})
			i++
		default:
			ls = append(ls, ln{'+', y[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ls = append(ls, ln{'-', x[i]})
	}
	for ; j < m; j++ {
		ls = append(ls, ln{'+', y[j]})
	}
	var sb strings.Builder
	const ctx = 2
	for idx := 0; idx < len(ls); {
		if ls[idx].k != ' ' {
			sb.WriteByte(ls[idx].k)
			sb.WriteString(ls[idx].s + "\n")
			idx++
			continue
		}
		end := idx
		for end < len(ls) && ls[end].k == ' ' {
			end++
		}
		run := ls[idx:end]
		if len(run) <= 2*ctx+1 {
			for _, l := range run {
				sb.WriteString(" " + l.s + "\n")
			}
		} else {
			if idx > 0 {
				for _, l := range run[:ctx] {
					sb.WriteString(" " + l.s + "\n")
				}
			}
			sb.WriteString("…\n")
			if end < len(ls) {
				for _, l := range run[len(run)-ctx:] {
					sb.WriteString(" " + l.s + "\n")
				}
			}
		}
		idx = end
	}
	return sb.String()
}

func splitLines(s string) []string {
	s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
