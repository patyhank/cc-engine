package fsshare

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := ReadFile(p)
	if err != nil || string(b) != "hello" {
		t.Fatalf("got %q, %v", b, err)
	}
	if _, err := ReadFile(p + ".missing"); !os.IsNotExist(err) {
		t.Fatalf("want not-exist, got %v", err)
	}
}

// An agent renames or deletes files we have open (rotation, cleanup). With
// plain os.Open this fails on Windows with a sharing violation. Note: renaming
// *over* an open file fails with ACCESS_DENIED on Windows (MoveFileEx) even
// with FILE_SHARE_DELETE, so handles must also be short-lived.
func TestOpenAllowsRenameAndDelete(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "t.jsonl")
	if err := os.WriteFile(p, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	moved := p + ".1"
	if err := os.Rename(p, moved); err != nil {
		t.Fatalf("rename an open file: %v", err)
	}
	b := make([]byte, 8)
	if n, _ := f.Read(b); n == 0 {
		t.Fatal("open handle unreadable after rename")
	}
	if err := os.Remove(moved); err != nil {
		t.Fatalf("delete an open file: %v", err)
	}
}
