// Package artifacts stores versioned artifacts and comments under ~/.cce/artifacts
// and keeps the registry of artifact kinds (renderers).
//
// Layout: <paths.Artifacts()>/<id>/meta.json plus v<N>/<file...> per immutable
// version. Versions are never rewritten; Update always appends v<N+1>.
//
// OWNER: agent "artifacts". Implements core.Artifacts. See docs/PLAN.md §1.6.
package artifacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/paths"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Size limits (per version).
const (
	MaxFileBytes    = 20 << 20
	MaxVersionBytes = 50 << 20
	MaxFiles        = 500
	MaxTitleLen     = 200
	MaxCommentLen   = 20000
)

var (
	ErrNotFound    = errors.New("artifacts: not found")
	ErrUnknownKind = errors.New("artifacts: unknown kind")
	ErrTooLarge    = errors.New("artifacts: version too large")
	ErrBadPath     = errors.New("artifacts: invalid file path")
)

// Store implements core.Artifacts.
type Store struct {
	root  string
	bus   core.Bus
	clock core.Clock

	mu    sync.Mutex
	metas map[model.ID]*meta
	kinds map[model.ArtifactKind]extapi.ArtifactKind
}

var _ core.Artifacts = (*Store)(nil)

type metaVersion struct {
	N       int       `json:"n"`
	Files   []string  `json:"files"`
	Author  string    `json:"author"`
	Note    string    `json:"note,omitempty"`
	Created time.Time `json:"created"`
}

type meta struct {
	ID       model.ID           `json:"id"`
	Kind     model.ArtifactKind `json:"kind"`
	Title    string             `json:"title"`
	Project  model.ID           `json:"project,omitempty"`
	Session  model.ID           `json:"session,omitempty"`
	Task     model.ID           `json:"task,omitempty"`
	Versions []metaVersion      `json:"versions"`
	Comments []model.Comment    `json:"comments,omitempty"`
	Created  time.Time          `json:"created"`
	Updated  time.Time          `json:"updated"`
}

// CoreRenderers are the renderer entry names app/web must provide.
var CoreRenderers = map[model.ArtifactKind]struct{ Title, Entry string }{
	model.KindMarkdown: {"文件", "renderers/markdown.html"},
	model.KindHTML:     {"HTML 頁面", "renderers/html.html"},
	model.KindMermaid:  {"圖表", "renderers/mermaid.html"},
	model.KindImage:    {"圖片", "renderers/image.html"},
	model.KindPlan:     {"計畫", "renderers/plan.html"},
}

// New opens the store under paths.Artifacts() (honours CCE_HOME), loading existing artifacts.
// bus may be nil. clock may be nil (time.Now).
func New(bus core.Bus, clock core.Clock) (*Store, error) {
	return NewAt(paths.Artifacts(), bus, clock)
}

// NewAt is New with an explicit root directory.
func NewAt(root string, bus core.Bus, clock core.Clock) (*Store, error) {
	if clock == nil {
		clock = time.Now
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	s := &Store{root: root, bus: bus, clock: clock, metas: map[model.ID]*meta{}, kinds: map[model.ArtifactKind]extapi.ArtifactKind{}}
	for k, v := range CoreRenderers {
		s.kinds[k] = extapi.ArtifactKind{Kind: k, Title: v.Title, Entry: v.Entry}
	}
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, e.Name(), "meta.json"))
		if err != nil {
			continue
		}
		var m meta
		if json.Unmarshal(b, &m) != nil || m.ID == "" || string(m.ID) != e.Name() {
			continue
		}
		s.metas[m.ID] = &m
	}
	return s, nil
}

// ---------------------------------------------------------------- kinds

func (s *Store) RegisterKind(k extapi.ArtifactKind) {
	if k.Kind == "" {
		return
	}
	s.mu.Lock()
	s.kinds[k.Kind] = k
	s.mu.Unlock()
}

func (s *Store) Kinds() []extapi.ArtifactKind {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]extapi.ArtifactKind, 0, len(s.kinds))
	for _, k := range s.kinds {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

// Kind returns one registered kind.
func (s *Store) Kind(k model.ArtifactKind) (extapi.ArtifactKind, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.kinds[k]
	return v, ok
}

// ---------------------------------------------------------------- paths

func (s *Store) dir(id model.ID) string { return filepath.Join(s.root, string(id)) }

// cleanFile validates a version-relative file name and returns its slash form.
func cleanFile(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "\\:\x00") || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("%w: %q", ErrBadPath, name)
	}
	c := path.Clean(name)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("%w: %q", ErrBadPath, name)
	}
	return c, nil
}

func validID(id model.ID) bool {
	if id == "" {
		return false
	}
	return !strings.ContainsAny(string(id), "/\\:.\x00")
}

func writeFileAtomic(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (s *Store) saveMeta(m *meta) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.dir(m.ID), "meta.json"), b)
}

// writeVersion writes v<N>/ atomically (staging dir + rename). It refuses to
// overwrite an existing version directory.
func (s *Store) writeVersion(id model.ID, v model.ArtifactVersion) (metaVersion, error) {
	if len(v.Files) == 0 {
		return metaVersion{}, fmt.Errorf("artifacts: version has no files")
	}
	if len(v.Files) > MaxFiles {
		return metaVersion{}, fmt.Errorf("%w: more than %d files", ErrTooLarge, MaxFiles)
	}
	total := 0
	names := make([]string, 0, len(v.Files))
	clean := map[string][]byte{}
	for name, body := range v.Files {
		c, err := cleanFile(name)
		if err != nil {
			return metaVersion{}, err
		}
		if _, dup := clean[c]; dup {
			return metaVersion{}, fmt.Errorf("%w: duplicate %q", ErrBadPath, name)
		}
		if len(body) > MaxFileBytes {
			return metaVersion{}, fmt.Errorf("%w: %s is %d bytes (max %d)", ErrTooLarge, name, len(body), MaxFileBytes)
		}
		total += len(body)
		clean[c] = body
		names = append(names, c)
	}
	if total > MaxVersionBytes {
		return metaVersion{}, fmt.Errorf("%w: %d bytes (max %d)", ErrTooLarge, total, MaxVersionBytes)
	}
	sort.Strings(names)
	final := filepath.Join(s.dir(id), "v"+strconv.Itoa(v.N))
	if _, err := os.Stat(final); err == nil {
		return metaVersion{}, fmt.Errorf("artifacts: version v%d already exists", v.N)
	}
	stage := final + ".tmp"
	_ = os.RemoveAll(stage)
	for _, n := range names {
		if err := writeFileAtomic(filepath.Join(stage, filepath.FromSlash(n)), clean[n]); err != nil {
			_ = os.RemoveAll(stage)
			return metaVersion{}, err
		}
	}
	if err := os.Rename(stage, final); err != nil {
		_ = os.RemoveAll(stage)
		return metaVersion{}, err
	}
	return metaVersion{N: v.N, Files: names, Author: v.Author, Note: v.Note, Created: v.Created}, nil
}

func (s *Store) readVersion(id model.ID, mv metaVersion) model.ArtifactVersion {
	v := model.ArtifactVersion{N: mv.N, Author: mv.Author, Note: mv.Note, Created: mv.Created, Files: map[string][]byte{}}
	for _, n := range mv.Files {
		if b, err := os.ReadFile(filepath.Join(s.dir(id), "v"+strconv.Itoa(mv.N), filepath.FromSlash(n))); err == nil {
			v.Files[n] = b
		}
	}
	return v
}

// build converts meta to the public type. withFiles loads file bodies.
func (s *Store) build(m *meta, withFiles bool) model.Artifact {
	a := model.Artifact{
		ID: m.ID, Kind: m.Kind, Title: m.Title, Project: m.Project, Session: m.Session, Task: m.Task,
		Comments: append([]model.Comment(nil), m.Comments...), Created: m.Created, Updated: m.Updated,
	}
	for _, mv := range m.Versions {
		if withFiles {
			a.Versions = append(a.Versions, s.readVersion(m.ID, mv))
		} else {
			a.Versions = append(a.Versions, model.ArtifactVersion{N: mv.N, Author: mv.Author, Note: mv.Note, Created: mv.Created})
		}
	}
	return a
}

func (s *Store) publish(m *meta) {
	if s.bus == nil {
		return
	}
	b, _ := json.Marshal(s.build(m, false))
	s.bus.Publish(model.Event{Kind: model.EvArtifact, Source: "core", Session: m.Session, Task: m.Task, Time: s.clock(), Data: b})
}

// ---------------------------------------------------------------- core.Artifacts

// Create stores a new artifact; a.Versions[0] is the first version (N forced to 1).
func (s *Store) Create(ctx context.Context, a model.Artifact) (model.Artifact, error) {
	if err := ctx.Err(); err != nil {
		return model.Artifact{}, err
	}
	if len(a.Versions) == 0 {
		return model.Artifact{}, fmt.Errorf("artifacts: Create needs Versions[0]")
	}
	if a.Kind == "" {
		a.Kind = model.KindMarkdown
	}
	if len(a.Title) > MaxTitleLen {
		a.Title = a.Title[:MaxTitleLen]
	}
	if a.ID == "" {
		a.ID = model.NewID("a")
	}
	if !validID(a.ID) {
		return model.Artifact{}, fmt.Errorf("artifacts: invalid id %q", a.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.kinds[a.Kind]; !ok {
		return model.Artifact{}, fmt.Errorf("%w: %q", ErrUnknownKind, a.Kind)
	}
	if _, exists := s.metas[a.ID]; exists {
		return model.Artifact{}, fmt.Errorf("artifacts: %s already exists", a.ID)
	}
	now := s.clock()
	v := a.Versions[0]
	v.N = 1
	v.Created = now
	mv, err := s.writeVersion(a.ID, v)
	if err != nil {
		_ = os.RemoveAll(s.dir(a.ID))
		return model.Artifact{}, err
	}
	m := &meta{ID: a.ID, Kind: a.Kind, Title: a.Title, Project: a.Project, Session: a.Session, Task: a.Task,
		Versions: []metaVersion{mv}, Created: now, Updated: now}
	if err := s.saveMeta(m); err != nil {
		_ = os.RemoveAll(s.dir(a.ID))
		return model.Artifact{}, err
	}
	s.metas[m.ID] = m
	s.publish(m)
	return s.build(m, true), nil
}

// Update appends an immutable version (N is assigned by the store).
func (s *Store) Update(ctx context.Context, id model.ID, v model.ArtifactVersion) (model.Artifact, error) {
	if err := ctx.Err(); err != nil {
		return model.Artifact{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.metas[id]
	if !ok {
		return model.Artifact{}, ErrNotFound
	}
	v.N = len(m.Versions) + 1
	v.Created = s.clock()
	mv, err := s.writeVersion(id, v)
	if err != nil {
		return model.Artifact{}, err
	}
	m.Versions = append(m.Versions, mv)
	m.Updated = v.Created
	if err := s.saveMeta(m); err != nil {
		m.Versions = m.Versions[:len(m.Versions)-1]
		_ = os.RemoveAll(filepath.Join(s.dir(id), "v"+strconv.Itoa(v.N)))
		return model.Artifact{}, err
	}
	s.publish(m)
	return s.build(m, true), nil
}

// Get returns the artifact with all version files loaded.
func (s *Store) Get(id model.ID) (model.Artifact, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.metas[id]
	if !ok {
		return model.Artifact{}, false
	}
	return s.build(m, true), true
}

// Meta is Get without file bodies (cheap; for lists and events).
func (s *Store) Meta(id model.ID) (model.Artifact, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.metas[id]
	if !ok {
		return model.Artifact{}, false
	}
	return s.build(m, false), true
}

// List returns artifacts of a session, newest first, without file bodies.
// An empty session lists everything.
func (s *Store) List(session model.ID) []model.Artifact {
	return s.filter(func(m *meta) bool { return session == "" || m.Session == session })
}

// ListProject returns artifacts of a project (empty = all projects), newest first.
func (s *Store) ListProject(project model.ID) []model.Artifact {
	return s.filter(func(m *meta) bool { return project == "" || m.Project == project })
}

// ListFor filters by project and session; empty values match anything.
func (s *Store) ListFor(project, session model.ID) []model.Artifact {
	return s.filter(func(m *meta) bool {
		return (project == "" || m.Project == project) && (session == "" || m.Session == session)
	})
}

func (s *Store) filter(keep func(*meta) bool) []model.Artifact {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []model.Artifact{}
	for _, m := range s.metas {
		if keep(m) {
			out = append(out, s.build(m, false))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Updated.Equal(out[j].Updated) {
			return out[i].Updated.After(out[j].Updated)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Version returns one version with files.
func (s *Store) Version(id model.ID, n int) (model.ArtifactVersion, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.metas[id]
	if !ok || n < 1 || n > len(m.Versions) {
		return model.ArtifactVersion{}, false
	}
	return s.readVersion(id, m.Versions[n-1]), true
}

// AddComment attaches a comment to an existing version (0 = latest).
func (s *Store) AddComment(id model.ID, c model.Comment) (model.Artifact, error) {
	if strings.TrimSpace(c.Text) == "" && len(c.Images) == 0 {
		return model.Artifact{}, fmt.Errorf("artifacts: empty comment")
	}
	if len(c.Text) > MaxCommentLen {
		return model.Artifact{}, fmt.Errorf("%w: comment over %d bytes", ErrTooLarge, MaxCommentLen)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.metas[id]
	if !ok {
		return model.Artifact{}, ErrNotFound
	}
	if c.Version == 0 {
		c.Version = len(m.Versions)
	}
	if c.Version < 1 || c.Version > len(m.Versions) {
		return model.Artifact{}, fmt.Errorf("artifacts: no version %d", c.Version)
	}
	if c.ID == "" {
		c.ID = model.NewID("c")
	}
	for _, e := range m.Comments {
		if e.ID == c.ID {
			return model.Artifact{}, fmt.Errorf("artifacts: duplicate comment id %s", c.ID)
		}
	}
	c.Sent = false
	c.Created = s.clock()
	m.Comments = append(m.Comments, c)
	m.Updated = c.Created
	if err := s.saveMeta(m); err != nil {
		m.Comments = m.Comments[:len(m.Comments)-1]
		return model.Artifact{}, err
	}
	s.publish(m)
	return s.build(m, true), nil
}

// MarkSent flags comments as delivered to an agent. The ids must all belong
// to one artifact (the common case); use MarkSentFor otherwise.
func (s *Store) MarkSent(id model.ID, commentIDs []model.ID) error {
	// core.Artifacts gives only comment ids, so find the owning artifact(s).
	s.mu.Lock()
	defer s.mu.Unlock()
	want := map[model.ID]bool{}
	for _, c := range commentIDs {
		want[c] = true
	}
	found := 0
	var touched []*meta
	for _, m := range s.metas {
		if id != "" && m.ID != id {
			continue
		}
		changed := false
		for i := range m.Comments {
			if want[m.Comments[i].ID] {
				found++
				if !m.Comments[i].Sent {
					m.Comments[i].Sent = true
					changed = true
				}
			}
		}
		if changed {
			touched = append(touched, m)
		}
	}
	if id != "" {
		if _, ok := s.metas[id]; !ok {
			return ErrNotFound
		}
	}
	if found < len(want) {
		return fmt.Errorf("artifacts: %d comment id(s) not found", len(want)-found)
	}
	for _, m := range touched {
		if err := s.saveMeta(m); err != nil {
			return err
		}
		s.publish(m)
	}
	return nil
}

// Unsent returns the unsent comments of an artifact.
func (s *Store) Unsent(id model.ID) []model.Comment {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.metas[id]
	if !ok {
		return nil
	}
	var out []model.Comment
	for _, c := range m.Comments {
		if !c.Sent {
			out = append(out, c)
		}
	}
	return out
}
