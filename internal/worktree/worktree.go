// Package worktree manages isolated git worktrees named after tasks (never
// after agents) and the land/merge flow.
//
// OWNER: agent "worktree". Implements core.Worktrees. See docs/PLAN.md §1.7.
package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/patyhank/cc-engine/internal/procattr"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
)

// Manager implements core.Worktrees using the git CLI.
type Manager struct {
	// Root overrides the directory holding worktrees for a repo (tests);
	// by default paths.Worktrees(<repo base name>).
	Root func(repoName string) string
}

var _ core.Worktrees = (*Manager)(nil)

// New returns a Manager.
func New() *Manager { return &Manager{} }

// SetupResult is the captured output of one Setup command.
type SetupResult struct {
	Command  string
	Output   string
	ExitCode int
}

// SetupError is returned by Create when the worktree exists but a Setup
// command failed. The returned WorktreeInfo is still valid.
type SetupError struct{ Result SetupResult }

func (e *SetupError) Error() string {
	return fmt.Sprintf("setup command %q failed (exit %d): %s", e.Result.Command, e.Result.ExitCode, strings.TrimSpace(e.Result.Output))
}

// ConflictError is returned by Land when the merge would conflict.
type ConflictError struct{ Paths []string }

func (e *ConflictError) Error() string {
	return "merge conflicts in: " + strings.Join(e.Paths, ", ")
}

// CreateResult is the detailed outcome of CreateWithHint.
type CreateResult struct {
	Info  core.WorktreeInfo
	Setup []SetupResult
}

// ------------------------------------------------------------------ git

type gitErr struct {
	args   []string
	stderr string
	err    error
}

func (e *gitErr) Error() string {
	return fmt.Sprintf("git %s: %v: %s", strings.Join(e.args, " "), e.err, strings.TrimSpace(e.stderr))
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	out, _, err := gitIn(ctx, dir, nil, args...)
	return out, err
}

func gitIn(ctx context.Context, dir string, stdin io.Reader, args ...string) (string, string, error) {
	full := append([]string{"-c", "core.quotepath=false"}, args...)
	cmd := procattr.Hide(exec.CommandContext(ctx, "git", full...))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	cmd.Stdin = stdin
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	if err != nil {
		return strings.TrimRight(so.String(), "\r\n"), se.String(), &gitErr{args, se.String() + so.String(), err}
	}
	return strings.TrimRight(so.String(), "\r\n"), se.String(), nil
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	var ge *gitErr
	if errors.As(err, &ge) {
		return exitCode(ge.err)
	}
	return -1
}

// shell runs a command line in dir, returning combined output.
func shell(ctx context.Context, dir, line string) (string, int) {
	var cmd *exec.Cmd
	if sh, err := exec.LookPath("sh"); err == nil {
		cmd = procattr.Hide(exec.CommandContext(ctx, sh, "-c", line))
	} else if runtime.GOOS == "windows" {
		cmd = procattr.Hide(exec.CommandContext(ctx, "cmd", "/C", line))
	} else {
		cmd = procattr.Hide(exec.CommandContext(ctx, "/bin/sh", "-c", line))
	}
	cmd.Dir = dir
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	if err != nil {
		code := exitCode(err)
		if code == 0 || code == -1 {
			buf.WriteString(err.Error())
			code = -1
		}
		return buf.String(), code
	}
	return buf.String(), 0
}

func (m *Manager) root(repo string) string {
	name := filepath.Base(repo)
	if m.Root != nil {
		d := m.Root(name)
		_ = os.MkdirAll(d, 0o755)
		return d
	}
	return paths.Worktrees(name)
}

func branchExists(ctx context.Context, repo, branch string) bool {
	_, err := git(ctx, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

func pathExists(p string) bool { _, err := os.Lstat(p); return err == nil }

// currentBase returns the checked-out branch name of repo, or the HEAD sha when detached.
func currentBase(ctx context.Context, repo string) (string, error) {
	if b, err := git(ctx, repo, "symbolic-ref", "--short", "-q", "HEAD"); err == nil && b != "" {
		return b, nil
	}
	return git(ctx, repo, "rev-parse", "HEAD")
}

func baseKey(branch string) string { return "branch." + branch + ".ccebase" }

// ------------------------------------------------------------------ Create

// Create implements core.Worktrees.
func (m *Manager) Create(ctx context.Context, opts core.WorktreeCreate) (core.WorktreeInfo, error) {
	r, err := m.CreateWithHint(ctx, opts, "")
	return r.Info, err
}

// CreateWithHint is Create plus an optional English slug hint for the branch
// name (used when Branch/Name are empty) and the captured Setup output.
// When a Setup command fails the worktree is kept and a *SetupError returned
// alongside a valid result.
func (m *Manager) CreateWithHint(ctx context.Context, opts core.WorktreeCreate, hint string) (CreateResult, error) {
	var res CreateResult
	repo, err := git(ctx, opts.Repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return res, fmt.Errorf("not a git repository: %s: %w", opts.Repo, err)
	}
	repo = filepath.Clean(repo)
	if hint == "" {
		hint = opts.Hint
	}

	branch := opts.Branch
	if branch == "" {
		if opts.Name != "" {
			branch = opts.Name
		} else {
			branch = Slug(opts.Title, hint)
		}
	}
	name := opts.Name
	if name == "" {
		name = dirName(branch)
	}
	root := m.root(repo)
	// Ensure unique branch and directory names.
	baseBranch, baseName := branch, name
	for i := 2; branchExists(ctx, repo, branch) || pathExists(filepath.Join(root, name)); i++ {
		branch = baseBranch + "-" + strconv.Itoa(i)
		name = baseName + "-" + strconv.Itoa(i)
	}
	wtPath := filepath.Join(root, name)

	base := opts.Base
	if base == "" || base == "HEAD" {
		if base, err = currentBase(ctx, repo); err != nil {
			return res, err
		}
	}
	if _, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", base+"^{commit}"); err != nil {
		return res, fmt.Errorf("unknown base %q: %w", base, err)
	}

	var patch string
	var untracked []string
	if opts.CarryChanges {
		if patch, err = git(ctx, repo, "diff", "HEAD", "--binary"); err != nil {
			return res, err
		}
		if patch != "" {
			patch += "\n"
		}
		u, err := git(ctx, repo, "ls-files", "--others", "--exclude-standard")
		if err != nil {
			return res, err
		}
		for _, l := range strings.Split(u, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				untracked = append(untracked, l)
			}
		}
	}

	if _, err := git(ctx, repo, "worktree", "add", "-b", branch, wtPath, base); err != nil {
		return res, err
	}
	_, _ = git(ctx, repo, "config", baseKey(branch), base)

	fail := func(err error) (CreateResult, error) {
		_ = m.removeAt(ctx, repo, wtPath, branch, true)
		return CreateResult{}, err
	}

	if opts.CarryChanges {
		if patch != "" {
			if _, _, err := gitIn(ctx, wtPath, strings.NewReader(patch), "apply", "--binary", "--whitespace=nowarn", "-"); err != nil {
				return fail(fmt.Errorf("carry changes: %w", err))
			}
		}
		for _, f := range untracked {
			if err := copyPath(filepath.Join(repo, f), filepath.Join(wtPath, f)); err != nil {
				return fail(fmt.Errorf("carry untracked %s: %w", f, err))
			}
		}
	}
	for _, f := range opts.CopyFiles {
		if err := copyRel(repo, wtPath, f); err != nil {
			return fail(err)
		}
	}

	res.Info = core.WorktreeInfo{Repo: repo, Name: name, Branch: branch, Path: wtPath, Base: base}
	for _, c := range opts.Setup {
		out, code := shell(ctx, wtPath, c)
		sr := SetupResult{Command: c, Output: out, ExitCode: code}
		res.Setup = append(res.Setup, sr)
		if code != 0 {
			return res, &SetupError{sr}
		}
	}
	if st, err := m.Status(ctx, res.Info); err == nil {
		res.Info = st
	}
	return res, nil
}

func copyRel(repo, wt, rel string) error {
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("copy file %q escapes the repository", rel)
	}
	src := filepath.Join(repo, clean)
	if !pathExists(src) {
		return nil // optional files (e.g. .env) may not exist
	}
	return copyPath(src, filepath.Join(wt, clean))
}

func copyPath(src, dst string) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(src, p)
			if d.IsDir() {
				if d.Name() == ".git" {
					return filepath.SkipDir
				}
				return os.MkdirAll(filepath.Join(dst, rel), 0o755)
			}
			return copyPath(p, filepath.Join(dst, rel))
		})
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, st.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// ------------------------------------------------------------------ List / Status

// List implements core.Worktrees: the cc-engine worktrees of repo.
func (m *Manager) List(ctx context.Context, repo string) ([]core.WorktreeInfo, error) {
	top, err := git(ctx, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	top = filepath.Clean(top)
	root := m.root(top)
	out, err := git(ctx, top, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var infos []core.WorktreeInfo
	for _, block := range strings.Split(out, "\n\n") {
		var path, branch string
		for _, l := range strings.Split(block, "\n") {
			l = strings.TrimSpace(l)
			switch {
			case strings.HasPrefix(l, "worktree "):
				path = filepath.Clean(strings.TrimPrefix(l, "worktree "))
			case strings.HasPrefix(l, "branch "):
				branch = strings.TrimPrefix(strings.TrimPrefix(l, "branch "), "refs/heads/")
			}
		}
		if path == "" || !isUnder(root, path) {
			continue
		}
		wt := core.WorktreeInfo{Repo: top, Name: filepath.Base(path), Branch: branch, Path: path}
		if b, err := git(ctx, top, "config", "--get", baseKey(branch)); err == nil && b != "" {
			wt.Base = b
		} else if b, err := currentBase(ctx, top); err == nil {
			wt.Base = b
		}
		if st, err := m.Status(ctx, wt); err == nil {
			wt = st
		}
		infos = append(infos, wt)
	}
	return infos, nil
}

// canonPath resolves symlinks and (on Windows) short names and case, falling
// back to the cleaned path when it does not exist.
func canonPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func isUnder(root, p string) bool {
	// Canonicalise both sides: on Windows one may be an 8.3 short path
	// (C:\Users\RUNNER~1\...) while git reports the long one.
	root, p = canonPath(root), canonPath(p)
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Status fills Ahead/Behind (vs Base) and Dirty.
func (m *Manager) Status(ctx context.Context, wt core.WorktreeInfo) (core.WorktreeInfo, error) {
	if wt.Base == "" {
		b, err := currentBase(ctx, wt.Repo)
		if err != nil {
			return wt, err
		}
		wt.Base = b
	}
	out, err := git(ctx, wt.Path, "rev-list", "--left-right", "--count", wt.Base+"..."+headRef(wt))
	if err != nil {
		return wt, err
	}
	f := strings.Fields(out)
	if len(f) != 2 {
		return wt, fmt.Errorf("unexpected rev-list output %q", out)
	}
	wt.Behind, _ = strconv.Atoi(f[0])
	wt.Ahead, _ = strconv.Atoi(f[1])
	st, err := git(ctx, wt.Path, "status", "--porcelain")
	if err != nil {
		return wt, err
	}
	wt.Dirty = 0
	for _, l := range strings.Split(st, "\n") {
		if strings.TrimSpace(l) != "" {
			wt.Dirty++
		}
	}
	return wt, nil
}

func headRef(wt core.WorktreeInfo) string {
	if wt.Branch != "" {
		return "refs/heads/" + wt.Branch
	}
	return "HEAD"
}

// Diff returns the patch of the worktree against the merge base with Base,
// including uncommitted changes to tracked files.
func (m *Manager) Diff(ctx context.Context, wt core.WorktreeInfo) (string, error) {
	if wt.Base == "" {
		b, err := currentBase(ctx, wt.Repo)
		if err != nil {
			return "", err
		}
		wt.Base = b
	}
	mb, err := git(ctx, wt.Path, "merge-base", wt.Base, "HEAD")
	if err != nil {
		return "", err
	}
	return git(ctx, wt.Path, "diff", mb)
}

// ------------------------------------------------------------------ Precheck

// Precheck simulates merging the worktree branch into Base using
// git merge-tree and returns the conflicting paths (empty when clean).
func (m *Manager) Precheck(ctx context.Context, wt core.WorktreeInfo) ([]string, error) {
	if wt.Base == "" {
		b, err := currentBase(ctx, wt.Repo)
		if err != nil {
			return nil, err
		}
		wt.Base = b
	}
	out, _, err := gitIn(ctx, wt.Repo, nil, "merge-tree", "--write-tree", "--name-only", wt.Base, headRef(wt))
	if err == nil {
		return nil, nil
	}
	if exitCode(err) != 1 {
		return nil, err
	}
	var conflicts []string
	lines := strings.Split(out, "\n")
	for _, l := range lines[1:] { // first line is the tree id
		l = strings.TrimSpace(l)
		if l == "" {
			break
		}
		conflicts = append(conflicts, l)
	}
	return conflicts, nil
}

// ------------------------------------------------------------------ Land

// Land implements core.Worktrees.
func (m *Manager) Land(ctx context.Context, wt core.WorktreeInfo, opts core.LandOptions) error {
	if wt.Base == "" {
		b, err := currentBase(ctx, wt.Repo)
		if err != nil {
			return err
		}
		wt.Base = b
	}
	strategy := opts.Strategy
	if strategy == "" {
		strategy = core.LandSquash
	}
	if st, err := m.Status(ctx, wt); err == nil && st.Dirty > 0 {
		return fmt.Errorf("worktree %s has %d uncommitted changes; commit them first", wt.Name, st.Dirty)
	}
	for _, c := range opts.Checks {
		if out, code := shell(ctx, wt.Path, c); code != 0 {
			return fmt.Errorf("check %q failed (exit %d): %s", c, code, strings.TrimSpace(out))
		}
	}
	msg := opts.Message
	if msg == "" {
		msg = "Merge " + wt.Branch
	}

	if strategy == core.LandPR {
		return landPR(ctx, wt, msg)
	}

	if strategy != core.LandSquash && strategy != core.LandMerge && strategy != core.LandRebase {
		return fmt.Errorf("unknown land strategy %q", strategy)
	}
	conflicts, err := m.Precheck(ctx, wt)
	if err != nil {
		return err
	}
	if len(conflicts) > 0 && strategy != core.LandRebase {
		return &ConflictError{conflicts}
	}
	// The main checkout must be on the base branch and clean.
	cur, err := git(ctx, wt.Repo, "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil || cur != wt.Base {
		return fmt.Errorf("repository %s must have base branch %q checked out (found %q)", wt.Repo, wt.Base, cur)
	}
	if st, err := git(ctx, wt.Repo, "status", "--porcelain", "--untracked-files=no"); err != nil {
		return err
	} else if st != "" {
		return fmt.Errorf("repository %s has uncommitted changes to tracked files; cannot land", wt.Repo)
	}

	switch strategy {
	case core.LandSquash:
		if _, err := git(ctx, wt.Repo, "merge", "--squash", wt.Branch); err != nil {
			_, _ = git(ctx, wt.Repo, "reset", "--hard", "HEAD")
			return err
		}
		if staged, _ := git(ctx, wt.Repo, "diff", "--cached", "--name-only"); staged != "" {
			if _, err := git(ctx, wt.Repo, "commit", "-m", msg); err != nil {
				return err
			}
		}
	case core.LandMerge:
		if _, err := git(ctx, wt.Repo, "merge", "--no-ff", "-m", msg, wt.Branch); err != nil {
			_, _ = git(ctx, wt.Repo, "merge", "--abort")
			return err
		}
	case core.LandRebase:
		if _, err := git(ctx, wt.Path, "rebase", wt.Base); err != nil {
			_, _ = git(ctx, wt.Path, "rebase", "--abort")
			if len(conflicts) > 0 {
				return &ConflictError{conflicts}
			}
			return err
		}
		if _, err := git(ctx, wt.Repo, "merge", "--ff-only", wt.Branch); err != nil {
			return err
		}
	}
	if opts.Cleanup {
		return m.Remove(ctx, wt, true)
	}
	return nil
}

func landPR(ctx context.Context, wt core.WorktreeInfo, msg string) error {
	if _, err := exec.LookPath("gh"); err != nil {
		return errors.New("gh CLI not found; cannot create a pull request")
	}
	if _, err := git(ctx, wt.Path, "push", "-u", "origin", wt.Branch); err != nil {
		return err
	}
	title, body, _ := strings.Cut(msg, "\n")
	args := []string{"pr", "create", "--head", wt.Branch, "--title", title, "--body", strings.TrimSpace(body)}
	if !strings.ContainsAny(wt.Base, "~^") && len(wt.Base) != 40 {
		args = append(args, "--base", wt.Base)
	}
	cmd := procattr.Hide(exec.CommandContext(ctx, "gh", args...))
	cmd.Dir = wt.Path
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("gh pr create: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ------------------------------------------------------------------ Remove

// Remove deletes the worktree and its branch. Without force it refuses when
// the worktree has uncommitted changes and keeps an unmerged branch.
func (m *Manager) Remove(ctx context.Context, wt core.WorktreeInfo, force bool) error {
	return m.removeAt(ctx, wt.Repo, wt.Path, wt.Branch, force)
}

// Cleanup removes a landed worktree and its branch (forced).
func (m *Manager) Cleanup(ctx context.Context, wt core.WorktreeInfo) error {
	return m.Remove(ctx, wt, true)
}

func (m *Manager) removeAt(ctx context.Context, repo, path, branch string, force bool) error {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, path)
	if pathExists(path) {
		if _, err := git(ctx, repo, args...); err != nil {
			return err
		}
	}
	_, _ = git(ctx, repo, "worktree", "prune")
	if branch != "" && branchExists(ctx, repo, branch) {
		flag := "-d"
		if force {
			flag = "-D"
		}
		if _, err := git(ctx, repo, "branch", flag, branch); err != nil && force {
			return err
		}
		_, _ = git(ctx, repo, "config", "--unset", baseKey(branch))
	}
	return nil
}
