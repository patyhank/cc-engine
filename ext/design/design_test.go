package design

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

type fakeArts struct{ m map[model.ID]*model.Artifact }

func (f *fakeArts) Create(_ context.Context, a model.Artifact) (model.Artifact, error) {
	a.ID = model.NewID("a")
	a.Versions[0].N = 1
	f.m[a.ID] = &a
	return a, nil
}
func (f *fakeArts) Update(_ context.Context, id model.ID, v model.ArtifactVersion) (model.Artifact, error) {
	a := f.m[id]
	v.N = len(a.Versions) + 1
	a.Versions = append(a.Versions, v)
	return *a, nil
}
func (f *fakeArts) Get(id model.ID) (model.Artifact, bool) {
	a, ok := f.m[id]
	if !ok {
		return model.Artifact{}, false
	}
	return *a, true
}

type fakeSess struct{ extapi.SessionsAPI }

func (fakeSess) Get(id model.ID) (model.Session, bool) {
	return model.Session{ID: id, Project: "p-1", Task: "t-1"}, id == "s-1"
}

type fakeHost struct {
	extapi.Host
	arts *fakeArts
}

func (f fakeHost) Artifacts() extapi.ArtifactsAPI { return f.arts }
func (f fakeHost) Sessions() extapi.SessionsAPI   { return fakeSess{} }
func (f fakeHost) Log() *slog.Logger              { return slog.Default() }

func tool(t *testing.T, name string) extapi.MCPTool {
	for _, x := range New().Manifest().Contributes.MCPTools {
		if x.Name == name {
			return x
		}
	}
	t.Fatalf("no tool %s", name)
	return extapi.MCPTool{}
}

func call(t *testing.T, h extapi.Host, name string, args any) (map[string]any, error) {
	t.Helper()
	b, _ := json.Marshal(args)
	v, err := tool(t, name).Handle(context.Background(), h, "s-1", b)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	raw, _ := json.Marshal(v)
	_ = json.Unmarshal(raw, &out)
	return out, nil
}

func TestManifest(t *testing.T) {
	m := New().Manifest()
	if m.ID != "ext.design" || len(m.Contributes.MCPTools) != 4 {
		t.Fatalf("%+v", m)
	}
	k := m.Contributes.ArtifactKinds[0]
	if k.Kind != "design" || len(k.Assets[k.Entry]) < 1000 || !strings.Contains(string(k.Assets[k.Entry]), "cce.comment.anchor") {
		t.Fatal("viewer asset missing")
	}
	for _, tl := range m.Contributes.MCPTools {
		if !json.Valid(tl.InputSchema) {
			t.Errorf("%s schema invalid", tl.Name)
		}
	}
}

func TestCreatePutRemoveGet(t *testing.T) {
	h := fakeHost{arts: &fakeArts{m: map[model.ID]*model.Artifact{}}}
	out, err := call(t, h, "create", map[string]any{"title": "App", "notes": "n",
		"boards": []map[string]any{{"name": "home", "html": "<h1>hi</h1>"}, {"name": "Detail Page", "html": "<p>d</p>", "w": 600}}})
	if err != nil {
		t.Fatal(err)
	}
	id := out["id"].(string)
	a := h.arts.m[model.ID(id)]
	if a.Kind != Kind || a.Project != "p-1" || a.Session != "s-1" {
		t.Fatalf("%+v", a)
	}
	c, _ := decodeCanvas(a.Versions[0].Files)
	if len(c.Boards) != 2 || c.Boards[1].File != "boards/Detail-Page.html" || c.Boards[1].X != defaultW+boardGap || c.Boards[1].W != 600 {
		t.Fatalf("%+v", c)
	}

	// replace home keeping position, move detail
	x := 5
	if _, err := call(t, h, "put_board", map[string]any{"id": id, "name": "home", "html": "<h1>v2</h1>", "title": "首頁"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, h, "put_board", map[string]any{"id": id, "name": "boards/Detail-Page.html", "html": "<p>d2</p>", "x": x}); err != nil {
		t.Fatal(err)
	}
	if len(a.Versions) != 3 {
		t.Fatalf("versions %d", len(a.Versions))
	}
	if string(a.Versions[0].Files["boards/home.html"]) != "<h1>hi</h1>" {
		t.Fatal("old version mutated")
	}
	c, _ = decodeCanvas(a.Versions[2].Files)
	if c.Boards[0].Title != "首頁" || c.Boards[0].X != 0 || c.Boards[1].X != 5 || len(c.Boards) != 2 {
		t.Fatalf("%+v", c)
	}

	if _, err := call(t, h, "remove_board", map[string]any{"id": id, "name": "home"}); err != nil {
		t.Fatal(err)
	}
	last := a.Latest()
	if _, still := last.Files["boards/home.html"]; still || len(last.Files) != 2 {
		t.Fatalf("files %v", last.Files)
	}
	if _, err := call(t, h, "remove_board", map[string]any{"id": id, "name": "home"}); err == nil {
		t.Fatal("double remove accepted")
	}

	a.Comments = []model.Comment{{ID: "c1", Anchor: "boards/x.html#body", Text: "bigger"}, {ID: "c2", Text: "old", Sent: true}}
	got, err := call(t, h, "get", map[string]any{"id": id, "include_html": true})
	if err != nil {
		t.Fatal(err)
	}
	if got["version"].(float64) != 4 || len(got["comments"].([]any)) != 1 || got["html"].(map[string]any)["boards/Detail-Page.html"] != "<p>d2</p>" {
		t.Fatalf("%v", got)
	}
	got, _ = call(t, h, "get", map[string]any{"id": id, "version": 1})
	if len(got["boards"].([]any)) != 2 {
		t.Fatalf("%v", got)
	}
	if _, err := call(t, h, "get", map[string]any{"id": id, "version": 99}); err == nil {
		t.Fatal("bad version accepted")
	}
}

func TestErrors(t *testing.T) {
	h := fakeHost{arts: &fakeArts{m: map[model.ID]*model.Artifact{}}}
	if _, err := call(t, h, "create", map[string]any{"title": ""}); err == nil {
		t.Fatal("empty title")
	}
	if _, err := call(t, h, "create", map[string]any{"title": "x", "boards": []map[string]any{{"name": "!!!", "html": "x"}}}); err == nil {
		t.Fatal("bad name")
	}
	if _, err := call(t, h, "put_board", map[string]any{"id": "nope", "name": "a", "html": "x"}); err == nil {
		t.Fatal("missing artifact")
	}
	h.arts.m["a-md"] = &model.Artifact{ID: "a-md", Kind: model.KindMarkdown, Versions: []model.ArtifactVersion{{N: 1}}}
	if _, err := call(t, h, "get", map[string]any{"id": "a-md"}); err == nil || !strings.Contains(err.Error(), "not a design") {
		t.Fatal(err)
	}
	if f, err := boardFile("../../etc/passwd"); err != nil || strings.Contains(f, "..") || strings.Count(f, "/") != 1 {
		t.Fatalf("%q %v", f, err)
	}
}
