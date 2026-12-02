package agents

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/patyhank/cc-engine/pkg/model"
)

func TestLookPathIn(t *testing.T) {
	dir := t.TempDir()
	name := "fakecli"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p, err := lookPathIn("fakecli", []string{"", filepath.Join(dir, "nope"), dir}); err != nil || p == "" {
		t.Fatalf("not found in fallback dir: %q %v", p, err)
	}
	if _, err := lookPathIn("fakecli", []string{filepath.Join(dir, "nope")}); err == nil {
		t.Fatal("expected not found")
	}
}

// An installed agent whose login state is "unknown" (agy has no status
// command) must still be reported installed so the GUI lists it.
func TestListKeepsUnknownLoginAgents(t *testing.T) {
	s := New(Options{
		LookPath: func(f string) (string, error) { return "/bin/" + f, nil },
		Run: func(_ context.Context, c Cmd) (Result, error) {
			return Result{Stdout: "1.5.22"}, nil
		},
	})
	l, err := s.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range l {
		if i.ID == model.AgentAgy && (!i.Installed || i.LoggedIn != LoginUnknown) {
			t.Fatalf("agy: %+v", i)
		}
	}
}
