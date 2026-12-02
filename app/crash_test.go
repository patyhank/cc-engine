package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

type textTerm struct {
	fakeTerm
	text string
}

func (t *textTerm) Text() string { return t.text }

func TestCrashWritesLogAndNotice(t *testing.T) {
	svc, _ := newTestServices(t)
	s := openTest(t, svc)
	m := svc.Sessions
	m.mu.Lock()
	m.entries[s.ID].term = &textTerm{text: "boot\nFATAL: kaboom\n[Process exited with code 7]"}
	m.mu.Unlock()

	m.exited(s.ID, 7)
	ci, ok := m.Crash(s.ID)
	if !ok || ci.Code != 7 || ci.Log == "" {
		t.Fatalf("crash = %+v %v", ci, ok)
	}
	if filepath.Dir(ci.Log) != paths.Logs() || !strings.HasPrefix(filepath.Base(ci.Log), string(s.ID)+"-") {
		t.Fatalf("log path %s", ci.Log)
	}
	b, err := os.ReadFile(ci.Log)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"agent:    claude", "session:  " + string(s.ID), "exit:     7", "command:", "FATAL: kaboom"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("log lacks %q:\n%s", want, b)
		}
	}
	if got := crashNotice(model.AgentClaude, 7); !strings.Contains(got, "已結束（代碼 7）") {
		t.Fatalf("notice = %q", got)
	}
	m.DismissCrash(s.ID)
	if _, ok := m.Crash(s.ID); ok {
		t.Fatal("dismiss kept the notice")
	}
}

func TestCleanExitWritesNoCrashLog(t *testing.T) {
	svc, _ := newTestServices(t)
	s := openTest(t, svc)
	svc.Sessions.exited(s.ID, 0)
	if _, ok := svc.Sessions.Crash(s.ID); ok {
		t.Fatal("exit 0 must not be a crash")
	}
	if es, _ := os.ReadDir(paths.Logs()); len(es) != 0 {
		t.Fatalf("unexpected logs: %v", es)
	}
}
