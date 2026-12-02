package projects

import (
	"path/filepath"
	"testing"
	"time"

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

func TestRenameValidation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.json")
	s, _ := Open(file)
	a, _ := s.Create("alpha", t.TempDir())
	b, _ := s.Create("beta", t.TempDir())
	if _, err := s.Rename(a.ID, "   "); err != ErrEmptyName {
		t.Fatalf("empty: %v", err)
	}
	if _, err := s.Rename(a.ID, " BETA "); err != ErrNameTaken {
		t.Fatalf("taken: %v", err)
	}
	if p, err := s.Rename(a.ID, "  my   shop "); err != nil || p.Name != "my shop" {
		t.Fatalf("trim: %v %q", err, p.Name)
	}
	// Renaming to its own name (other case) is fine.
	if p, err := s.Rename(b.ID, "BETA"); err != nil || p.Name != "BETA" {
		t.Fatalf("self: %v %q", err, p.Name)
	}
	if _, err := s.Rename("nope", "x"); err != ErrNotFound {
		t.Fatalf("notfound: %v", err)
	}
	s2, _ := Open(file)
	if got, _ := s2.Get(a.ID); got.Name != "my shop" {
		t.Fatalf("not persisted: %q", got.Name)
	}
}

func TestCreateDedupesName(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "p.json"))
	a, _ := s.Create("api", t.TempDir())
	b, _ := s.Create(" api ", t.TempDir())
	c, _ := s.Create("", t.TempDir())
	if a.Name != "api" || b.Name != "api (2)" || c.Name == "" {
		t.Fatalf("%q %q %q", a.Name, b.Name, c.Name)
	}
}

func TestLastOpened(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.json")
	s, _ := Open(file)
	p, _ := s.Create("p", t.TempDir())
	if p.LastOpened.IsZero() {
		t.Fatal("Create should set LastOpened")
	}
	time.Sleep(5 * time.Millisecond)
	q, err := s.Touch(p.ID)
	if err != nil || !q.LastOpened.After(p.LastOpened) {
		t.Fatalf("touch: %v %v %v", err, p.LastOpened, q.LastOpened)
	}
	s2, _ := Open(file)
	if got, _ := s2.Get(p.ID); !got.LastOpened.Equal(q.LastOpened) {
		t.Fatal("LastOpened not persisted")
	}
	if _, err := s.Touch("nope"); err != ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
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
