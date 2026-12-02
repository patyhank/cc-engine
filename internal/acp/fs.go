package acp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// maxReadBytes caps fs/read_text_file.
const maxReadBytes = 16 << 20

// FS serves fs/read_text_file and fs/write_text_file for an agent, restricted
// to the project folders (writes) plus a few extra read-only roots such as the
// attachments directory.
type FS struct {
	write []string
	read  []string
}

// NewFS allows reading and writing under writeRoots and reading under readRoots.
func NewFS(writeRoots []string, readRoots ...string) *FS {
	f := &FS{}
	for _, r := range writeRoots {
		if r = cleanRoot(r); r != "" {
			f.write = append(f.write, r)
		}
	}
	f.read = append(f.read, f.write...)
	for _, r := range readRoots {
		if r = cleanRoot(r); r != "" {
			f.read = append(f.read, r)
		}
	}
	return f
}

func cleanRoot(r string) string {
	if r == "" {
		return ""
	}
	if abs, err := filepath.Abs(r); err == nil {
		r = abs
	}
	return resolveLinks(filepath.Clean(r))
}

// resolveLinks evaluates symlinks of the deepest existing ancestor of p.
func resolveLinks(p string) string {
	rest := ""
	cur := p
	for {
		if _, err := os.Lstat(cur); err == nil {
			if r, err := filepath.EvalSymlinks(cur); err == nil {
				cur = r
			}
			return filepath.Join(cur, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// Allowed resolves p and reports whether it lies in the allowed roots.
func (f *FS) Allowed(p string, write bool) (string, error) {
	if !filepath.IsAbs(p) {
		return "", &RPCError{Code: CodeInvalidParams, Message: "path must be absolute: " + p}
	}
	r := resolveLinks(filepath.Clean(p))
	roots := f.read
	if write {
		roots = f.write
	}
	for _, root := range roots {
		if within(root, r) {
			return r, nil
		}
	}
	verb := "read"
	if write {
		verb = "write"
	}
	return "", &RPCError{Code: CodeInvalidParams, Message: fmt.Sprintf("cannot %s %s: outside the project folders", verb, p)}
}

// Read returns the file text, optionally the 1-based line..line+limit-1 window.
func (f *FS) Read(req ReadTextFileRequest) (string, error) {
	p, err := f.Allowed(req.Path, false)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", &RPCError{Code: CodeInvalidParams, Message: err.Error()}
	}
	if st.IsDir() {
		return "", &RPCError{Code: CodeInvalidParams, Message: p + " is a directory"}
	}
	if st.Size() > maxReadBytes {
		return "", &RPCError{Code: CodeInvalidParams, Message: "file too large"}
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", &RPCError{Code: CodeInternal, Message: err.Error()}
	}
	s := string(b)
	if req.Line <= 1 && req.Limit <= 0 {
		return s, nil
	}
	lines := strings.SplitAfter(s, "\n")
	start := 0
	if req.Line > 1 {
		start = req.Line - 1
	}
	if start > len(lines) {
		start = len(lines)
	}
	end := len(lines)
	if req.Limit > 0 && start+req.Limit < end {
		end = start + req.Limit
	}
	return strings.Join(lines[start:end], ""), nil
}

// Write replaces (or creates) a file, creating parent directories.
func (f *FS) Write(req WriteTextFileRequest) error {
	p, err := f.Allowed(req.Path, true)
	if err != nil {
		return err
	}
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return &RPCError{Code: CodeInvalidParams, Message: p + " is a directory"}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return &RPCError{Code: CodeInternal, Message: err.Error()}
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.WriteFile(p, []byte(req.Content), mode); err != nil {
		return &RPCError{Code: CodeInternal, Message: err.Error()}
	}
	return nil
}
