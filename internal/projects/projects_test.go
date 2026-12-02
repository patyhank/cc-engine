package projects

import (
	"path/filepath"
	"testing"

	"github.com/patyhank/cc-engine/pkg/model"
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

func TestSetDefaultsPersists(t *testing.T) {
	file := filepath.Join(t.TempDir(), "projects.json")
	s, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := s.Create("p", t.TempDir())
	if _, err := s.SetDefaults(p.ID, model.AgentAgy, "gemini-x"); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s2.Get(p.ID)
	if got.DefaultAgent != model.AgentAgy || got.DefaultModel != "gemini-x" {
		t.Fatalf("defaults not persisted: %+v", got)
	}
	if _, err := s.SetDefaults("nope", "", ""); err != ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}
