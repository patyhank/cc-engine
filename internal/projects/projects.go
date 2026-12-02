// Package projects stores projects (named groups of folders) in
// ~/.cce/projects.json and implements core.Projects.
package projects

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/model"
)

var (
	ErrNotFound  = errors.New("projects: not found")
	ErrEmptyName = errors.New("projects: name is empty")
	ErrNameTaken = errors.New("projects: name already used by another project")
)

// cleanName trims a project name and collapses inner whitespace runs.
func cleanName(s string) string { return strings.Join(strings.Fields(s), " ") }

// nameTaken reports whether another project already uses name (case-insensitive).
func (s *Store) nameTaken(name string, except model.ID) bool {
	for _, p := range s.list {
		if p.ID != except && strings.EqualFold(p.Name, name) {
			return true
		}
	}
	return false
}

type Store struct {
	mu   sync.Mutex
	file string
	list []model.Project
}

// Open loads the store from ~/.cce/projects.json (or file, if non-empty).
func Open(file string) (*Store, error) {
	if file == "" {
		file = filepath.Join(paths.Home(), "projects.json")
	}
	s := &Store{file: file}
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &s.list)
	} else if os.IsNotExist(err) {
		err = nil
	}
	return s, err
}

func (s *Store) save() error {
	_ = os.MkdirAll(filepath.Dir(s.file), 0o755)
	b, _ := json.MarshalIndent(s.list, "", "  ")
	tmp := s.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
}

func folder(p string) model.Folder {
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	_, gerr := os.Stat(filepath.Join(p, ".git"))
	return model.Folder{Path: filepath.Clean(p), Name: filepath.Base(p), IsGit: gerr == nil}
}

func (s *Store) List() []model.Project {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]model.Project(nil), s.list...)
}

func (s *Store) idx(id model.ID) int {
	for i := range s.list {
		if s.list[i].ID == id {
			return i
		}
	}
	return -1
}

func (s *Store) Get(id model.ID) (model.Project, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.idx(id); i >= 0 {
		return s.list[i], true
	}
	return model.Project{}, false
}

func (s *Store) Create(name string, folders ...string) (model.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	p := model.Project{ID: model.NewID("p"), Name: cleanName(name), Created: now, LastOpened: now}
	for _, f := range folders {
		p.Folders = append(p.Folders, folder(f))
	}
	if p.Name == "" && len(p.Folders) > 0 {
		p.Name = p.Folders[0].Name
	}
	if p.Name == "" {
		p.Name = "Project"
	}
	// Creating never fails on a clashing name: "api" becomes "api (2)".
	base := p.Name
	for n := 2; s.nameTaken(p.Name, ""); n++ {
		p.Name = fmt.Sprintf("%s (%d)", base, n)
	}
	s.list = append(s.list, p)
	return p, s.save()
}

func (s *Store) mutate(id model.ID, fn func(p *model.Project)) (model.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.idx(id)
	if i < 0 {
		return model.Project{}, ErrNotFound
	}
	fn(&s.list[i])
	return s.list[i], s.save()
}

func (s *Store) AddFolder(id model.ID, path string) (model.Project, error) {
	f := folder(path)
	return s.mutate(id, func(p *model.Project) {
		for _, x := range p.Folders {
			if strings.EqualFold(x.Path, f.Path) {
				return
			}
		}
		p.Folders = append(p.Folders, f)
	})
}

func (s *Store) RemoveFolder(id model.ID, path string) (model.Project, error) {
	f := folder(path)
	return s.mutate(id, func(p *model.Project) {
		out := p.Folders[:0]
		for _, x := range p.Folders {
			if !strings.EqualFold(x.Path, f.Path) {
				out = append(out, x)
			}
		}
		p.Folders = out
	})
}

// Rename sets the project's name: trimmed, not empty, and not used by another
// project (case-insensitive).
func (s *Store) Rename(id model.ID, name string) (model.Project, error) {
	name = cleanName(name)
	if name == "" {
		return model.Project{}, ErrEmptyName
	}
	s.mu.Lock()
	taken := s.nameTaken(name, id)
	s.mu.Unlock()
	if taken {
		return model.Project{}, ErrNameTaken
	}
	return s.mutate(id, func(p *model.Project) { p.Name = name })
}

// Touch records that the project was just opened (LastOpened = now).
func (s *Store) Touch(id model.ID) (model.Project, error) {
	return s.mutate(id, func(p *model.Project) { p.LastOpened = time.Now() })
}

// SetDefaults sets the project's default agent and model for new tabs (empty
// values follow the global default).
func (s *Store) SetDefaults(id model.ID, agent model.AgentID, mdl string) (model.Project, error) {
	return s.mutate(id, func(p *model.Project) { p.DefaultAgent, p.DefaultModel = agent, mdl })
}

func (s *Store) Delete(id model.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.idx(id)
	if i < 0 {
		return ErrNotFound
	}
	s.list = append(s.list[:i], s.list[i+1:]...)
	return s.save()
}

// ForPath matches a folder or anything below it, and worktrees under
// ~/.cce/wt/<folder name>/ (worktree.Create uses the folder's base name).
func (s *Store) ForPath(path string) (model.Project, bool) {
	abs, _ := filepath.Abs(path)
	abs = strings.ToLower(filepath.Clean(abs))
	wt := strings.ToLower(filepath.Join(paths.Home(), "wt")) + string(filepath.Separator)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.list {
		for _, f := range p.Folders {
			fp := strings.ToLower(f.Path)
			if abs == fp || strings.HasPrefix(abs, fp+string(filepath.Separator)) {
				return p, true
			}
			if strings.HasPrefix(abs, wt+strings.ToLower(f.Name)+string(filepath.Separator)) {
				return p, true
			}
		}
	}
	return model.Project{}, false
}
