package projects

import (
	"path/filepath"
	"testing"
)

func TestStore(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "p.json"))
	if err != nil {
		t.Fatal(err)
	}
	a, b := filepath.Join(dir, "api"), filepath.Join(dir, "web")
	p, err := s.Create("shop", a)
	if err != nil {
		t.Fatal(err)
	}
	if p, err = s.AddFolder(p.ID, b); err != nil || len(p.Folders) != 2 {
		t.Fatalf("add: %v %v", err, p.Folders)
	}
	if got, ok := s.ForPath(filepath.Join(b, "src", "x.ts")); !ok || got.ID != p.ID {
		t.Fatal("ForPath failed")
	}
	s2, _ := Open(filepath.Join(dir, "p.json"))
	if len(s2.List()) != 1 || len(s2.List()[0].Folders) != 2 {
		t.Fatal("not persisted")
	}
}
