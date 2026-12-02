package artifacts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/internal/bus"
	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

func newStore(t *testing.T) (*Store, *bus.Bus, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("CCE_HOME", root)
	b := bus.New()
	s, err := New(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, b, root
}

func mk(project, session model.ID, body string) model.Artifact {
	return model.Artifact{Kind: model.KindMarkdown, Title: "t", Project: project, Session: session,
		Versions: []model.ArtifactVersion{{Author: "claude", Files: map[string][]byte{"index": []byte(body)}}}}
}

func TestCreateUpdateImmutable(t *testing.T) {
	s, b, root := newStore(t)
	ch, cancel := b.Subscribe(model.EvArtifact)
	defer cancel()
	ctx := context.Background()
	a, err := s.Create(ctx, mk("p1", "s1", "one"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Versions[0].N != 1 || string(a.Versions[0].Files["index"]) != "one" {
		t.Fatalf("%+v", a.Versions)
	}
	a2, err := s.Update(ctx, a.ID, model.ArtifactVersion{Author: "user", Files: map[string][]byte{"index": []byte("two"), "img/a.png": {1, 2}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(a2.Versions) != 2 || a2.Latest().N != 2 {
		t.Fatalf("%+v", a2.Versions)
	}
	v1, _ := s.Version(a.ID, 1)
	if string(v1.Files["index"]) != "one" {
		t.Fatal("v1 changed")
	}
	if _, err := os.Stat(filepath.Join(root, "artifacts", string(a.ID), "v2", "img", "a.png")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		ev := <-ch
		if ev.Kind != model.EvArtifact || ev.Session != "s1" || strings.Contains(string(ev.Data), "dGhl") {
			t.Fatalf("event %+v", ev)
		}
	}
	// reload from disk
	s2, err := New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s2.Get(a.ID)
	if !ok || len(got.Versions) != 2 || string(got.Versions[1].Files["index"]) != "two" || got.Versions[1].Author != "user" {
		t.Fatalf("reload: %+v ok=%v", got, ok)
	}
	if _, err := s.Update(ctx, "nope", model.ArtifactVersion{Files: map[string][]byte{"index": nil}}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestListByProjectSession(t *testing.T) {
	s, _, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, mk("p1", "s1", "a"))
	b, _ := s.Create(ctx, mk("p1", "s2", "b"))
	c, _ := s.Create(ctx, mk("p2", "s3", "c"))
	if _, err := s.Update(ctx, a.ID, model.ArtifactVersion{Files: map[string][]byte{"index": []byte("a2")}}); err != nil {
		t.Fatal(err)
	}
	if got := s.ListProject("p1"); len(got) != 2 || got[0].ID != a.ID {
		t.Fatalf("%v", got)
	}
	if got := s.List("s3"); len(got) != 1 || got[0].ID != c.ID {
		t.Fatal(got)
	}
	if got := s.ListFor("p1", "s2"); len(got) != 1 || got[0].ID != b.ID {
		t.Fatal(got)
	}
	if got := s.List(""); len(got) != 3 || got[0].Versions[0].Files != nil {
		t.Fatal("expected all, without bodies")
	}
}

func TestCommentsAndMarkSent(t *testing.T) {
	s, _, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, mk("p", "s", "x"))
	a, err := s.AddComment(a.ID, model.Comment{Anchor: "body>p:nth-child(2)", Text: "bigger"})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Comments) != 1 || a.Comments[0].Version != 1 || a.Comments[0].ID == "" {
		t.Fatalf("%+v", a.Comments)
	}
	if _, err := s.AddComment(a.ID, model.Comment{Version: 9, Text: "x"}); err == nil {
		t.Fatal("bad version accepted")
	}
	if _, err := s.AddComment(a.ID, model.Comment{Text: " "}); err == nil {
		t.Fatal("empty accepted")
	}
	cid := a.Comments[0].ID
	if len(s.Unsent(a.ID)) != 1 {
		t.Fatal("unsent")
	}
	if err := s.MarkSent(a.ID, []model.ID{cid}); err != nil {
		t.Fatal(err)
	}
	if len(s.Unsent(a.ID)) != 0 {
		t.Fatal("still unsent")
	}
	if err := s.MarkSent(a.ID, []model.ID{"c-missing"}); err == nil {
		t.Fatal("missing id accepted")
	}
	s2, _ := New(nil, nil)
	g, _ := s2.Get(a.ID)
	if !g.Comments[0].Sent {
		t.Fatal("sent flag not persisted")
	}
}

func TestLimitsAndPaths(t *testing.T) {
	s, _, root := newStore(t)
	ctx := context.Background()
	big := make([]byte, MaxFileBytes+1)
	if _, err := s.Create(ctx, mk("p", "s", string(big))); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(root, "artifacts")); len(ents) != 0 {
		t.Fatal("failed create left files behind")
	}
	for _, bad := range []string{"../x", "/abs", "a/../../x", "c:evil", "a\\b", ""} {
		a := mk("p", "s", "x")
		a.Versions[0].Files = map[string][]byte{bad: []byte("x")}
		if _, err := s.Create(ctx, a); !errors.Is(err, ErrBadPath) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := s.Create(ctx, model.Artifact{Kind: model.KindMarkdown}); err == nil {
		t.Fatal("no versions accepted")
	}
	a := mk("p", "s", "x")
	a.Kind = "nope"
	if _, err := s.Create(ctx, a); !errors.Is(err, ErrUnknownKind) {
		t.Fatal(err)
	}
}

func TestKinds(t *testing.T) {
	s, _, _ := newStore(t)
	ks := s.Kinds()
	if len(ks) != 5 {
		t.Fatalf("%v", ks)
	}
	for _, k := range ks {
		if !strings.HasPrefix(k.Entry, "renderers/") || !strings.HasSuffix(k.Entry, ".html") {
			t.Errorf("%+v", k)
		}
	}
	s.RegisterKind(extapi.ArtifactKind{Kind: "design", Title: "設計畫布", Entry: "renderers/design.html"})
	if _, ok := s.Kind("design"); !ok || len(s.Kinds()) != 6 {
		t.Fatal("register")
	}
	if _, err := s.Create(context.Background(), model.Artifact{Kind: "design", Versions: []model.ArtifactVersion{{Files: map[string][]byte{"canvas.json": []byte("{}")}}}}); err != nil {
		t.Fatal(err)
	}
}
