package acp

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/patyhank/cc-engine/internal/procattr"
)

const defaultOutputLimit = 1 << 20

// Terminals implements terminal/* for one session: commands run with os/exec,
// output is captured (the oldest bytes are dropped past the byte limit).
type Terminals struct {
	fs   *FS
	dir  string // default cwd
	mu   sync.Mutex
	next int
	m    map[string]*terminal
	// OnExit is called when a terminal's process ended (may be nil).
	OnExit func(id string)
}

type terminal struct {
	cmd       *exec.Cmd
	mu        sync.Mutex
	buf       []byte
	limit     int
	truncated bool
	done      chan struct{}
	exit      ExitStatus
	killed    bool
}

// NewTerminals creates the manager; dir is the default working directory and
// fs restricts requested cwds (nil: unrestricted).
func NewTerminals(fs *FS, dir string) *Terminals {
	return &Terminals{fs: fs, dir: dir, m: map[string]*terminal{}}
}

type termWriter struct{ t *terminal }

func (w termWriter) Write(p []byte) (int, error) {
	t := w.t
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit {
		cut := len(t.buf) - t.limit
		for cut < len(t.buf) && !utf8.RuneStart(t.buf[cut]) {
			cut++
		}
		t.buf = append([]byte(nil), t.buf[cut:]...)
		t.truncated = true
	}
	return len(p), nil
}

// resolveCommand turns (command, args) into an exec invocation. Some agents
// send a whole command line as "command" with no args: that goes to the shell.
func resolveCommand(command string, args []string) (string, []string) {
	if len(args) == 0 && strings.ContainsAny(command, " \t") {
		if _, err := exec.LookPath(command); err != nil {
			if _, serr := os.Stat(command); serr != nil {
				return shellCommand(command)
			}
		}
	}
	return command, args
}

// Create starts a command and returns its terminal id.
func (ts *Terminals) Create(req CreateTerminalRequest) (string, error) {
	if req.Command == "" {
		return "", &RPCError{Code: CodeInvalidParams, Message: "command is empty"}
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = ts.dir
	} else if ts.fs != nil {
		p, err := ts.fs.Allowed(cwd, false)
		if err != nil {
			return "", err
		}
		cwd = p
	}
	name, args := resolveCommand(req.Command, req.Args)
	cmd := procattr.Hide(exec.Command(name, args...))
	cmd.Dir = cwd
	cmd.Env = os.Environ()
	for _, e := range req.Env {
		cmd.Env = append(cmd.Env, e.Name+"="+e.Value)
	}
	prepare(cmd)
	limit := req.OutputByteLimit
	if limit <= 0 {
		limit = defaultOutputLimit
	}
	t := &terminal{cmd: cmd, limit: limit, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = termWriter{t}, termWriter{t}
	if err := cmd.Start(); err != nil {
		return "", &RPCError{Code: CodeInternal, Message: err.Error()}
	}
	ts.mu.Lock()
	ts.next++
	id := "term-" + strconv.Itoa(ts.next)
	ts.m[id] = t
	ts.mu.Unlock()
	go func() {
		err := cmd.Wait()
		t.mu.Lock()
		switch {
		case t.killed:
			sig := "SIGKILL"
			t.exit.Signal = &sig
		case err == nil:
			z := 0
			t.exit.ExitCode = &z
		default:
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				c := ee.ExitCode()
				t.exit.ExitCode = &c
			} else {
				c := -1
				t.exit.ExitCode = &c
			}
		}
		t.mu.Unlock()
		close(t.done)
		if ts.OnExit != nil {
			ts.OnExit(id)
		}
	}()
	return id, nil
}

func (ts *Terminals) get(id string) (*terminal, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := ts.m[id]
	if t == nil {
		return nil, &RPCError{Code: CodeInvalidParams, Message: "unknown terminal " + id}
	}
	return t, nil
}

func (t *terminal) status() *ExitStatus {
	select {
	case <-t.done:
		e := t.exit
		return &e
	default:
		return nil
	}
}

// Output returns the captured output so far.
func (ts *Terminals) Output(id string) (TerminalOutputResponse, error) {
	t, err := ts.get(id)
	if err != nil {
		return TerminalOutputResponse{}, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return TerminalOutputResponse{Output: string(t.buf), Truncated: t.truncated, ExitStatus: t.status()}, nil
}

// Text is the captured output as a string ("" for an unknown terminal).
func (ts *Terminals) Text(id string) string {
	r, err := ts.Output(id)
	if err != nil {
		return ""
	}
	return r.Output
}

// Wait blocks until the command exits (or cancel is closed).
func (ts *Terminals) Wait(id string, cancel <-chan struct{}) (ExitStatus, error) {
	t, err := ts.get(id)
	if err != nil {
		return ExitStatus{}, err
	}
	select {
	case <-t.done:
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.exit, nil
	case <-cancel:
		return ExitStatus{}, errors.New("cancelled")
	}
}

// Kill terminates the command but keeps the terminal (output stays readable).
func (ts *Terminals) Kill(id string) error {
	t, err := ts.get(id)
	if err != nil {
		return err
	}
	t.kill()
	return nil
}

func (t *terminal) kill() {
	select {
	case <-t.done:
		return
	default:
	}
	t.mu.Lock()
	t.killed = true
	t.mu.Unlock()
	killTree(t.cmd.Process)
}

// Release kills a still-running command and forgets the terminal.
func (ts *Terminals) Release(id string) error {
	t, err := ts.get(id)
	if err != nil {
		return err
	}
	t.kill()
	ts.mu.Lock()
	delete(ts.m, id)
	ts.mu.Unlock()
	return nil
}

// Close kills and forgets every terminal.
func (ts *Terminals) Close() {
	ts.mu.Lock()
	all := ts.m
	ts.m = map[string]*terminal{}
	ts.mu.Unlock()
	for _, t := range all {
		t.kill()
	}
}
