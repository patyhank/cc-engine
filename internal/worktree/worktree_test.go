package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newRepo(t *testing.T) (*Manager, string) {
	t.Helper()
	t.Setenv("CCE_HOME", t.TempDir())
	repo := filepath.Join(t.TempDir(), "myrepo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "init", "-b", "main")
	run(t, repo, "config", "user.name", "T")
	run(t, repo, "config", "user.email", "t@example.com")
	run(t, repo, "config", "commit.gpgsign", "false")
	run(t, repo, "config", "core.autocrlf", "false")
	write(t, filepath.Join(repo, "a.txt"), "one\n")
	write(t, filepath.Join(repo, ".gitignore"), ".env\n")
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-m", "init")
	top := run(t, repo, "rev-parse", "--show-toplevel")
	return New(), filepath.Clean(top)
}

func commitIn(t *testing.T, dir, file, content, msg string) {
	t.Helper()
	write(t, filepath.Join(dir, file), content)
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-m", msg)
}

func TestSlug(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	cases := []struct{ title, hint, want string }{
		{"Fix concurrent logout", "", "fix/concurrent-logout"},
		{"修復並發登出", "fix concurrent logout", "fix/concurrent-logout"},
		{"重構登入流程", "login flow", "refactor/login-flow"},
		{"新增匯出功能", "export", "feat/export"},
		{"Update the readme", "", "task/update-the-readme"},
		{"效能優化", "perf: cache lookups", "perf/cache-lookups"},
	}
	for _, c := range cases {
		if got := slugAt(now, c.title, c.hint); got != c.want {
			t.Errorf("slug(%q,%q)=%q want %q", c.title, c.hint, got, c.want)
		}
	}
	got := slugAt(now, "完全中文標題", "")
	if !strings.HasPrefix(got, "task/20261202-") || len(got) != len("task/20261202-")+6 {
		t.Errorf("fallback = %q", got)
	}
	if got := slugAt(now, "修好登入", ""); !strings.HasPrefix(got, "fix/20261202-") {
		t.Errorf("cjk prefix fallback = %q", got)
	}
}

func TestCreateCJKUniqueCopyCarrySetup(t *testing.T) {
	ctx := context.Background()
	m, repo := newRepo(t)
	write(t, filepath.Join(repo, ".env"), "SECRET=1\n")
	write(t, filepath.Join(repo, "a.txt"), "one\nlocal edit\n") // tracked change
	write(t, filepath.Join(repo, "new.txt"), "untracked\n")

	res, err := m.CreateWithHint(ctx, core.WorktreeCreate{
		Repo: repo, Title: "修復並發登出", CopyFiles: []string{".env", "missing.cfg"},
		CarryChanges: true, Setup: []string{"echo ready"},
	}, "fix concurrent-logout")
	if err != nil {
		t.Fatal(err)
	}
	wt := res.Info
	if wt.Branch != "fix/concurrent-logout" || wt.Name != "fix-concurrent-logout" || wt.Base != "main" {
		t.Fatalf("info = %+v", wt)
	}
	if _, err := os.Stat(wt.Path); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(wt.Path, ".env")); string(b) != "SECRET=1\n" {
		t.Errorf(".env = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(wt.Path, "a.txt")); string(b) != "one\nlocal edit\n" {
		t.Errorf("carried a.txt = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(wt.Path, "new.txt")); string(b) != "untracked\n" {
		t.Errorf("carried new.txt = %q", b)
	}
	// original intact
	if b, _ := os.ReadFile(filepath.Join(repo, "a.txt")); string(b) != "one\nlocal edit\n" {
		t.Errorf("original modified: %q", b)
	}
	if len(res.Setup) != 1 || !strings.Contains(res.Setup[0].Output, "ready") {
		t.Errorf("setup = %+v", res.Setup)
	}
	if wt.Dirty < 2 {
		t.Errorf("dirty = %d", wt.Dirty)
	}

	// Same title again: unique names.
	res2, err := m.CreateWithHint(ctx, core.WorktreeCreate{Repo: repo, Title: "修復並發登出"}, "fix concurrent-logout")
	if err != nil {
		t.Fatal(err)
	}
	if res2.Info.Branch != "fix/concurrent-logout-2" || res2.Info.Name != "fix-concurrent-logout-2" {
		t.Errorf("second = %+v", res2.Info)
	}

	// CJK title, no hint: fallback name.
	r3, err := m.Create(ctx, core.WorktreeCreate{Repo: repo, Title: "整理文件"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r3.Branch, "docs/") {
		t.Errorf("branch = %q", r3.Branch)
	}

	list, err := m.List(ctx, repo)
	if err != nil || len(list) != 3 {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

func TestSetupFailureKeepsWorktree(t *testing.T) {
	m, repo := newRepo(t)
	res, err := m.CreateWithHint(context.Background(), core.WorktreeCreate{Repo: repo, Title: "x", Setup: []string{"exit 3"}}, "chore setup")
	var se *SetupError
	if !errors.As(err, &se) || se.Result.ExitCode != 3 {
		t.Fatalf("err = %v", err)
	}
	if _, e := os.Stat(res.Info.Path); e != nil {
		t.Error("worktree should remain")
	}
}

func TestStatusDiffRemove(t *testing.T) {
	ctx := context.Background()
	m, repo := newRepo(t)
	wt, err := m.Create(ctx, core.WorktreeCreate{Repo: repo, Title: "feat status check"})
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, wt.Path, "b.txt", "b\n", "add b")
	commitIn(t, repo, "c.txt", "c\n", "add c on main")
	write(t, filepath.Join(wt.Path, "dirty.txt"), "x")
	st, err := m.Status(ctx, wt)
	if err != nil {
		t.Fatal(err)
	}
	if st.Ahead != 1 || st.Behind != 1 || st.Dirty != 1 {
		t.Errorf("status = %+v", st)
	}
	d, err := m.Diff(ctx, wt)
	if err != nil || !strings.Contains(d, "b.txt") || strings.Contains(d, "c.txt") {
		t.Errorf("diff = %q, %v", d, err)
	}
	if err := m.Remove(ctx, wt, false); err == nil {
		t.Error("remove of dirty worktree without force should fail")
	}
	if err := m.Remove(ctx, wt, true); err != nil {
		t.Fatal(err)
	}
	if branchExists(ctx, repo, wt.Branch) || pathExists(wt.Path) {
		t.Error("branch or dir still exists")
	}
}

func TestPrecheckConflicts(t *testing.T) {
	ctx := context.Background()
	m, repo := newRepo(t)
	wt, _ := m.Create(ctx, core.WorktreeCreate{Repo: repo, Title: "fix conflict"})
	commitIn(t, wt.Path, "a.txt", "from branch\n", "branch edit")
	if c, err := m.Precheck(ctx, wt); err != nil || len(c) != 0 {
		t.Fatalf("clean precheck = %v, %v", c, err)
	}
	commitIn(t, repo, "a.txt", "from main\n", "main edit")
	c, err := m.Precheck(ctx, wt)
	if err != nil || len(c) != 1 || c[0] != "a.txt" {
		t.Fatalf("conflicts = %v, %v", c, err)
	}
	err = m.Land(ctx, wt, core.LandOptions{Strategy: core.LandSquash})
	var ce *ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("land err = %v", err)
	}
	if run(t, repo, "status", "--porcelain") != "" {
		t.Error("repo left dirty")
	}
}

func TestLandStrategies(t *testing.T) {
	for _, s := range []core.LandStrategy{core.LandSquash, core.LandMerge, core.LandRebase} {
		t.Run(string(s), func(t *testing.T) {
			ctx := context.Background()
			m, repo := newRepo(t)
			wt, err := m.Create(ctx, core.WorktreeCreate{Repo: repo, Title: "feat land " + string(s)})
			if err != nil {
				t.Fatal(err)
			}
			commitIn(t, wt.Path, "b.txt", "b\n", "add b")
			commitIn(t, wt.Path, "d.txt", "d\n", "add d")
			commitIn(t, repo, "c.txt", "c\n", "add c on main")

			err = m.Land(ctx, wt, core.LandOptions{Strategy: s, Message: "landed " + string(s), Checks: []string{"exit 1"}})
			if err == nil || !strings.Contains(err.Error(), "check") {
				t.Fatalf("failing check should block: %v", err)
			}
			if err := m.Land(ctx, wt, core.LandOptions{Strategy: s, Message: "landed " + string(s), Checks: []string{"exit 0"}, Cleanup: true}); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{"b.txt", "c.txt", "d.txt"} {
				if !pathExists(filepath.Join(repo, f)) {
					t.Errorf("%s missing on main", f)
				}
			}
			log := run(t, repo, "log", "--format=%s")
			switch s {
			case core.LandSquash:
				if !strings.HasPrefix(log, "landed squash") || strings.Contains(log, "add b") {
					t.Errorf("log = %q", log)
				}
			case core.LandMerge:
				if !strings.HasPrefix(log, "landed merge") || !strings.Contains(log, "add b") {
					t.Errorf("log = %q", log)
				}
			case core.LandRebase:
				if !strings.HasPrefix(log, "add d") || strings.Contains(log, "landed") {
					t.Errorf("log = %q", log)
				}
			}
			if branchExists(ctx, repo, wt.Branch) || pathExists(wt.Path) {
				t.Error("cleanup did not remove worktree and branch")
			}
		})
	}
}

func TestLandRefusesDirtyWorktree(t *testing.T) {
	ctx := context.Background()
	m, repo := newRepo(t)
	wt, _ := m.Create(ctx, core.WorktreeCreate{Repo: repo, Title: "fix dirty"})
	write(t, filepath.Join(wt.Path, "z.txt"), "z")
	if err := m.Land(ctx, wt, core.LandOptions{Strategy: core.LandMerge}); err == nil {
		t.Fatal("expected error for dirty worktree")
	}
}
