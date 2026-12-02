package crashlog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRotatorRotatesAndKeeps(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.log")
	r, err := NewRotator(p, 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for i := 0; i < 8; i++ {
		if _, err := r.Write([]byte(strings.Repeat(string(rune('a'+i)), 60))); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{"", ".1", ".2", ".3"} {
		if _, err := os.Stat(p + s); err != nil {
			t.Fatalf("missing %q: %v", s, err)
		}
	}
	if _, err := os.Stat(p + ".4"); err == nil {
		t.Fatal("kept more than 3 rotated files")
	}
	cur, _ := os.ReadFile(p)
	if string(cur) != strings.Repeat("h", 60) {
		t.Fatalf("current file = %q", cur)
	}
	old, _ := os.ReadFile(p + ".1")
	if string(old) != strings.Repeat("g", 60) {
		t.Fatalf(".1 = %q", old)
	}
}

func TestSetupWritesLogAndReport(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	path, err := Setup("cc-engine")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Close)
	Report("boom", []byte("stack-here"))
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "PANIC: boom") || !strings.Contains(string(b), "stack-here") {
		t.Fatalf("log = %q", b)
	}
}

func TestWriteSession(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	var scr []string
	for i := 0; i < 500; i++ {
		scr = append(scr, "line"+string(rune('A'+i%26)))
	}
	scr[499] = "LAST"
	end := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p, err := WriteSession(SessionReport{
		Agent: "claude", Session: "s_1", Task: "t_9", Argv: `"claude" "--x"`, Code: 3,
		Started: end.Add(-time.Minute), Ended: end, Screen: strings.Join(scr, "\n"), Detail: "stderr: oops",
	})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p) != "s_1-20260102-030405.log" {
		t.Fatalf("name = %s", filepath.Base(p))
	}
	b, _ := os.ReadFile(p)
	s := string(b)
	for _, want := range []string{"agent:    claude", "session:  s_1", "task:     t_9", `command:  "claude" "--x"`, "exit:     3", "started:", "ended:", "stderr: oops", "LAST"} {
		if !strings.Contains(s, want) {
			t.Errorf("report lacks %q:\n%s", want, s)
		}
	}
	if got := strings.Count(s, "\nline"); got != ScreenLines-1 {
		t.Errorf("screen lines kept = %d, want %d", got, ScreenLines-1)
	}
}
