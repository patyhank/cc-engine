// Package crashlog gives cc-engine its own diagnostics under paths.Logs():
// a size-rotated process log (cc-engine.log for the GUI, relay.log for the
// hidden relay subcommands), a panic recovery that records the stack there,
// and per-session crash reports written when an agent process dies.
package crashlog

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/paths"
)

const (
	// MaxSize is the size at which a log file is rotated.
	MaxSize = 5 << 20
	// Keep is how many rotated files (name.1 .. name.N) are kept.
	Keep = 3
)

// Rotator is an io.Writer appending to a file that is rotated to name.1,
// name.2, ... when it would pass Max bytes. Several processes may append to the
// same file (relays); a rotation another process blocks is skipped.
type Rotator struct {
	Path string
	Max  int64
	Keep int

	mu   sync.Mutex
	f    *os.File
	size int64
}

// NewRotator opens (creating) the log file at path.
func NewRotator(path string, max int64, keep int) (*Rotator, error) {
	r := &Rotator{Path: path, Max: max, Keep: keep}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *Rotator) open() error {
	if err := os.MkdirAll(filepath.Dir(r.Path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(r.Path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	r.f, r.size = f, st.Size()
	return nil
}

// Write implements io.Writer.
func (r *Rotator) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return 0, os.ErrClosed
	}
	if r.size > 0 && r.size+int64(len(p)) > r.Max {
		r.rotate()
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// rotate shifts name -> name.1 -> ... and reopens name. Errors are ignored: a
// failed rename (file held by another process) just keeps appending.
func (r *Rotator) rotate() {
	_ = r.f.Close()
	r.f = nil
	_ = os.Remove(fmt.Sprintf("%s.%d", r.Path, r.Keep))
	for i := r.Keep - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", r.Path, i), fmt.Sprintf("%s.%d", r.Path, i+1))
	}
	_ = os.Rename(r.Path, r.Path+".1")
	if err := r.open(); err != nil {
		r.f, r.size = nil, 0 // Write then reports os.ErrClosed
	}
}

// Close closes the file.
func (r *Rotator) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// bestEffort ignores write errors, so a missing stderr (GUI subsystem
// builds) never stops the file copy of a log line.
type bestEffort struct{ w io.Writer }

func (b bestEffort) Write(p []byte) (int, error) { _, _ = b.w.Write(p); return len(p), nil }

var (
	mu      sync.Mutex
	current *Rotator
)

// Setup sends the standard logger to paths.Logs()/<name>.log (rotated at
// MaxSize, Keep files) and to stderr. It returns the log file path; on error
// the logger is left on stderr.
func Setup(name string) (string, error) {
	path := filepath.Join(paths.Logs(), name+".log")
	r, err := NewRotator(path, MaxSize, Keep)
	if err != nil {
		return path, err
	}
	mu.Lock()
	if current != nil {
		_ = current.Close()
	}
	current = r
	mu.Unlock()
	log.SetOutput(io.MultiWriter(r, bestEffort{os.Stderr}))
	setCrashOutput(name)
	return path, nil
}

// setCrashOutput sends what the runtime prints when the process dies — an
// unrecovered panic on any goroutine, or a fatal error such as "concurrent
// map writes" that recover cannot catch — to paths.Logs()/<name>-crash.log.
// A GUI process has no visible stderr, so without it such deaths vanish.
func setCrashOutput(name string) {
	if testing.Testing() {
		return // the runtime would hold the file open past the test's temp dir
	}
	f, err := os.OpenFile(filepath.Join(paths.Logs(), name+"-crash.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	fmt.Fprintf(f, "\n=== %s pid %d started %s\n", name, os.Getpid(), time.Now().Format(time.RFC3339))
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	_ = f.Close() // SetCrashOutput keeps its own duplicate
}

// Close stops file logging (the logger goes back to stderr).
func Close() {
	mu.Lock()
	defer mu.Unlock()
	log.SetOutput(os.Stderr)
	if current != nil {
		_ = current.Close()
		current = nil
	}
}

// Recover is deferred at the top of a process: a panic is written with its
// stack to the log (and stderr) and the process exits with status 2.
func Recover() {
	if v := recover(); v != nil {
		Report(v, debug.Stack())
		os.Exit(2)
	}
}

// Report logs a recovered panic value with its stack.
func Report(v any, stack []byte) {
	log.Printf("cc-engine: PANIC: %v\n%s", v, stack)
}

// SessionReport is the content of a per-session crash log.
type SessionReport struct {
	Agent   string
	Session string
	Task    string
	Argv    string // the launch command line as logged
	Dir     string
	Code    int
	Started time.Time
	Ended   time.Time
	// Screen is the terminal's text (screen and scrollback); Detail holds other
	// sections (ACP stderr and last messages).
	Screen string
	Detail string
}

// TailLines keeps the last n lines of s.
func TailLines(s string, n int) string {
	s = strings.TrimRight(s, "\r\n ")
	if n <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ScreenLines is how many trailing terminal lines a crash log keeps.
const ScreenLines = 300

// WriteSession writes the report to paths.Logs()/<session>-<timestamp>.log and
// returns its path.
func WriteSession(r SessionReport) (string, error) {
	end := r.Ended
	if end.IsZero() {
		end = time.Now()
	}
	name := fmt.Sprintf("%s-%s.log", safeName(r.Session), end.Format("20060102-150405"))
	path := filepath.Join(paths.Logs(), name)
	var b strings.Builder
	line := func(k, v string) { fmt.Fprintf(&b, "%-9s %s\n", k+":", v) }
	line("agent", r.Agent)
	line("session", r.Session)
	line("task", r.Task)
	line("dir", r.Dir)
	line("command", r.Argv)
	line("exit", fmt.Sprint(r.Code))
	if !r.Started.IsZero() {
		line("started", r.Started.Format(time.RFC3339))
	}
	line("ended", end.Format(time.RFC3339))
	if r.Detail != "" {
		b.WriteString("\n----- details -----\n")
		b.WriteString(strings.TrimRight(r.Detail, "\n"))
		b.WriteString("\n")
	}
	if r.Screen != "" {
		fmt.Fprintf(&b, "\n----- terminal (last %d lines) -----\n", ScreenLines)
		b.WriteString(TailLines(r.Screen, ScreenLines))
		b.WriteString("\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || r < 32 {
			return '_'
		}
		return r
	}, s)
}
