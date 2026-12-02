package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

func agyFakeHome(t *testing.T) string {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	p, _ := agyConfigPath()
	return p
}

func writeCfg(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readCfg(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const userCfg = "{\n \"mcpServers\": {\"stitch\": {\"command\": \"node\", \"args\": [\"a\"]}},\n \"other\": {\"x\": 1}\n}\n"

func TestAgyMergeKeepsUserKeysAndRestoresBytes(t *testing.T) {
	p := agyFakeHome(t)
	writeCfg(t, p, userCfg)
	if w, err := AcquireAgy("s1", "/x/cc-engine"); err != nil || w != "" {
		t.Fatal(w, err)
	}
	got := readCfg(t, p)
	for _, want := range []string{"cc-engine", "/x/cc-engine", "stitch", "\"other\""} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
	if m, _ := filepath.Glob(filepath.Join(paths.Home(), "backup", "agy", "*", "mcp_config.json")); len(m) != 1 {
		t.Fatalf("backup = %v", m)
	}
	if w, err := ReleaseAgy("s1"); err != nil || w != "" {
		t.Fatal(w, err)
	}
	if readCfg(t, p) != userCfg {
		t.Fatalf("not restored: %s", readCfg(t, p))
	}
	if _, err := os.Stat(agyJournalPath()); !os.IsNotExist(err) {
		t.Fatal("journal remains")
	}
}

func TestAgyRefcount(t *testing.T) {
	p := agyFakeHome(t)
	writeCfg(t, p, userCfg)
	for _, s := range []string{"s1", "s2"} {
		if _, err := AcquireAgy(model.ID("s"+s), "/x/cc-engine"); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = ReleaseAgy("ss1")
	if !strings.Contains(readCfg(t, p), "cc-engine") {
		t.Fatal("restored while a session is still open")
	}
	_, _ = ReleaseAgy("ss2")
	if readCfg(t, p) != userCfg {
		t.Fatal("not restored after last release")
	}
}

func TestAgyUserEditDuringSessionSurvives(t *testing.T) {
	p := agyFakeHome(t)
	writeCfg(t, p, userCfg)
	if _, err := AcquireAgy("s1", "/x/cc-engine"); err != nil {
		t.Fatal(err)
	}
	// the user adds a server meanwhile
	cur := readCfg(t, p)
	writeCfg(t, p, strings.Replace(cur, "\"stitch\"", "\"added\": {\"url\": \"http://h\"}, \"stitch\"", 1))
	if w, err := ReleaseAgy("s1"); err != nil || w != "" {
		t.Fatal(w, err)
	}
	got := readCfg(t, p)
	if strings.Contains(got, "cc-engine") || !strings.Contains(got, "added") || !strings.Contains(got, "stitch") || !strings.Contains(got, "other") {
		t.Fatalf("got %s", got)
	}
}

func TestAgyEditedEntryIsAmbiguous(t *testing.T) {
	p := agyFakeHome(t)
	writeCfg(t, p, userCfg)
	_, _ = AcquireAgy("s1", "/x/cc-engine")
	writeCfg(t, p, strings.Replace(readCfg(t, p), "/x/cc-engine", "/other", 1))
	w, err := ReleaseAgy("s1")
	if err != nil || w == "" {
		t.Fatalf("want warning, got %q %v", w, err)
	}
	if !strings.Contains(readCfg(t, p), "/other") {
		t.Fatal("edited entry was removed")
	}
}

func TestAgyNoConfigFileIsRemoved(t *testing.T) {
	p := agyFakeHome(t)
	if _, err := AcquireAgy("s1", "/x/cc-engine"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readCfg(t, p), "cc-engine") {
		t.Fatal("not injected")
	}
	_, _ = ReleaseAgy("s1")
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("created file should be removed")
	}
}

func TestAgyExistingEntryLeftAlone(t *testing.T) {
	p := agyFakeHome(t)
	cfg := "{\"mcpServers\":{\"cc-engine\":{\"command\":\"mine\"}}}"
	writeCfg(t, p, cfg)
	w, err := AcquireAgy("s1", "/x/cc-engine")
	if err != nil || w == "" || readCfg(t, p) != cfg {
		t.Fatal(w, err)
	}
	_, _ = ReleaseAgy("s1")
	if readCfg(t, p) != cfg {
		t.Fatal("touched")
	}
}

func TestAgyCrashRecovery(t *testing.T) {
	p := agyFakeHome(t)
	writeCfg(t, p, userCfg)
	if _, err := AcquireAgy("s1", "/x/cc-engine"); err != nil {
		t.Fatal(err)
	}
	// live owner: recovery must not touch it
	if _, err := RecoverAgy(); err != nil || !strings.Contains(readCfg(t, p), "cc-engine") {
		t.Fatal("recovered under a live session", err)
	}
	// simulate a crashed GUI: sessions owned by a dead pid
	j, _ := readJournal()
	j.Sessions = []agySessions{{"s1", 0x7ffffff0}}
	if err := writeJournal(j); err != nil {
		t.Fatal(err)
	}
	if w, err := RecoverAgy(); err != nil || w != "" {
		t.Fatal(w, err)
	}
	if readCfg(t, p) != userCfg {
		t.Fatalf("not recovered: %s", readCfg(t, p))
	}
}

func TestAgyLaunchWiresCleanup(t *testing.T) {
	s := newTestService(t, nil)
	p, _ := agyConfigPath()
	writeCfg(t, p, userCfg)
	plan, err := s.Launch(t.Context(), core.LaunchRequest{Agent: model.AgentAgy, Session: "s-agy", Dir: "/w", Interactive: true, RelayExe: relay})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readCfg(t, p), "cc-engine") {
		t.Fatal("not injected at launch")
	}
	plan.Cleanup()
	if readCfg(t, p) != userCfg {
		t.Fatal("not restored by Cleanup")
	}
}
