package acp

import (
	"bufio"
	"io"
	"log/slog"
	"strings"
	"sync"
)

// ringLog keeps the last lines an agent wrote to stderr.
type ringLog struct {
	mu    sync.Mutex
	lines []string
	max   int
}

func newRingLog(max int) *ringLog { return &ringLog{max: max} }

func (r *ringLog) add(l string) {
	r.mu.Lock()
	r.lines = append(r.lines, l)
	if len(r.lines) > r.max {
		r.lines = append(r.lines[:0:0], r.lines[len(r.lines)-r.max:]...)
	}
	r.mu.Unlock()
}

func (r *ringLog) tail(n int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.lines
	if n > 0 && len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

// copyFrom reads src to EOF, logging each line at debug level.
func (r *ringLog) copyFrom(src io.Reader, log *slog.Logger) {
	sc := bufio.NewScanner(src)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		l := strings.TrimRight(sc.Text(), "\r")
		if l == "" {
			continue
		}
		r.add(l)
		log.Debug("agent stderr", "line", trunc(l, 300))
	}
}
