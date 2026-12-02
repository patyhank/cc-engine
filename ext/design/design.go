// Package design is the design-canvas artifact kind (artboards, interactive
// preview, element comments) with design_* MCP tools. Imports only
// pkg/extapi and pkg/model.
//
// Data model of a "design" artifact version:
//
//	canvas.json            {"boards":[{"file","x","y","w","h","title"}],"notes":""}
//	boards/<name>.html     one self-contained HTML document per artboard
//
// Comment anchors are "<board file>#<css path>", e.g.
// "boards/home.html#body>div:nth-of-type(2)>button:nth-of-type(1)".
//
// OWNER: agent "artifacts". See docs/PLAN.md §1.6.
package design

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Kind is the artifact kind registered by this extension.
const Kind model.ArtifactKind = "design"

// Entry is the renderer entry inside Assets.
const Entry = "renderers/design.html"

//go:embed assets/design.html
var viewerHTML []byte

const (
	defaultW  = 1280
	defaultH  = 800
	boardGap  = 80
	maxBoards = 100
)

// Board is one artboard on the canvas.
type Board struct {
	File  string `json:"file"`
	X     int    `json:"x"`
	Y     int    `json:"y"`
	W     int    `json:"w"`
	H     int    `json:"h"`
	Title string `json:"title"`
}

// Canvas is canvas.json.
type Canvas struct {
	Boards []Board `json:"boards"`
	Notes  string  `json:"notes"`
}

type ext struct{}

// New returns the design extension.
func New() extapi.Extension { return ext{} }

func (ext) Activate(ctx context.Context, h extapi.Host) error { return nil }
func (ext) Deactivate() error                                 { return nil }

func (ext) Manifest() extapi.Manifest {
	return extapi.Manifest{
		ID:          "ext.design",
		Name:        "設計",
		Version:     "0.1.0",
		Description: "設計畫布：多個 artboard、可縮放平移、互動預覽、對單一元素留言。",
		Builtin:     true,
		Permissions: []extapi.Permission{extapi.PermWriteArtifacts, extapi.PermReadProject},
		Contributes: extapi.Contributes{
			ArtifactKinds: []extapi.ArtifactKind{{
				Kind: Kind, Title: "設計畫布", Entry: Entry,
				Assets: map[string][]byte{Entry: viewerHTML},
			}},
			MCPTools: tools(),
		},
	}
}

func tools() []extapi.MCPTool {
	boardProps := `"name":{"type":"string","description":"board id, e.g. home (becomes boards/home.html)"},"title":{"type":"string"},"html":{"type":"string","description":"full HTML document of the artboard"},"x":{"type":"integer"},"y":{"type":"integer"},"w":{"type":"integer","description":"width px, default 1280"},"h":{"type":"integer","description":"height px, default 800"}`
	return []extapi.MCPTool{
		{
			Name:        "create",
			Description: "Create a design canvas artifact (kind design) with optional initial artboards. Returns its id.",
			InputSchema: json.RawMessage(`{"type":"object","required":["title"],"properties":{"title":{"type":"string"},"notes":{"type":"string"},"boards":{"type":"array","items":{"type":"object","required":["name","html"],"properties":{` + boardProps + `}}}}}`),
			Handle:      handleCreate,
		},
		{
			Name:        "put_board",
			Description: "Add or replace one artboard on a design canvas; produces a new immutable version. Position/size default to auto-layout to the right of the last board.",
			InputSchema: json.RawMessage(`{"type":"object","required":["id","name","html"],"properties":{"id":{"type":"string","description":"artifact id"},` + boardProps + `,"note":{"type":"string","description":"version note"}}}`),
			Handle:      handlePut,
		},
		{
			Name:        "remove_board",
			Description: "Remove an artboard from a design canvas (new version).",
			InputSchema: json.RawMessage(`{"type":"object","required":["id","name"],"properties":{"id":{"type":"string"},"name":{"type":"string"}}}`),
			Handle:      handleRemove,
		},
		{
			Name:        "get",
			Description: "Read a design canvas: layout, board files, and the user's unsent comments (anchors are boards/<name>.html#<css path>). Set include_html to also return board sources.",
			InputSchema: json.RawMessage(`{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"version":{"type":"integer"},"include_html":{"type":"boolean"}}}`),
			Handle:      handleGet,
		},
	}
}

// ---------------------------------------------------------------- helpers

var slugRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// boardFile maps a board name to its file key.
func boardFile(name string) (string, error) {
	n := strings.TrimSpace(name)
	n = strings.TrimPrefix(n, "boards/")
	n = strings.TrimSuffix(n, ".html")
	n = strings.Trim(slugRe.ReplaceAllString(n, "-"), "-")
	if n == "" {
		return "", errors.New("board name is required (letters, digits, - _)")
	}
	if len(n) > 64 {
		n = n[:64]
	}
	return "boards/" + n + ".html", nil
}

func decodeCanvas(files map[string][]byte) (Canvas, error) {
	var c Canvas
	b, ok := files["canvas.json"]
	if !ok {
		return c, errors.New("canvas.json missing: not a design artifact")
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("canvas.json: %w", err)
	}
	return c, nil
}

func (c Canvas) find(file string) int {
	for i, b := range c.Boards {
		if b.File == file {
			return i
		}
	}
	return -1
}

// nextX lays a new board to the right of everything.
func (c Canvas) nextX() int {
	x := 0
	for i, b := range c.Boards {
		if e := b.X + b.W + boardGap; i == 0 || e > x {
			x = e
		}
	}
	return x
}

func encode(c Canvas) []byte {
	if c.Boards == nil {
		c.Boards = []Board{}
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return b
}

type boardArgs struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	HTML  string `json:"html"`
	X     *int   `json:"x"`
	Y     *int   `json:"y"`
	W     int    `json:"w"`
	H     int    `json:"h"`
}

// apply upserts a board into canvas+files.
func (a boardArgs) apply(c *Canvas, files map[string][]byte) error {
	file, err := boardFile(a.Name)
	if err != nil {
		return err
	}
	if strings.TrimSpace(a.HTML) == "" {
		return fmt.Errorf("board %s: html is empty", a.Name)
	}
	i := c.find(file)
	if i < 0 {
		if len(c.Boards) >= maxBoards {
			return fmt.Errorf("too many boards (max %d)", maxBoards)
		}
		b := Board{File: file, X: c.nextX(), W: defaultW, H: defaultH, Title: strings.TrimSuffix(strings.TrimPrefix(file, "boards/"), ".html")}
		c.Boards = append(c.Boards, b)
		i = len(c.Boards) - 1
	}
	b := &c.Boards[i]
	if a.Title != "" {
		b.Title = a.Title
	}
	if a.X != nil {
		b.X = *a.X
	}
	if a.Y != nil {
		b.Y = *a.Y
	}
	if a.W > 0 {
		b.W = a.W
	}
	if a.H > 0 {
		b.H = a.H
	}
	files[file] = []byte(a.HTML)
	return nil
}

func copyFiles(m map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func load(h extapi.Host, id string) (model.Artifact, *model.ArtifactVersion, error) {
	if id == "" {
		return model.Artifact{}, nil, errors.New("id is required")
	}
	a, ok := h.Artifacts().Get(model.ID(id))
	if !ok {
		return a, nil, fmt.Errorf("artifact %s not found", id)
	}
	if a.Kind != Kind {
		return a, nil, fmt.Errorf("artifact %s is kind %q, not a design canvas", id, a.Kind)
	}
	v := a.Latest()
	if v == nil {
		return a, nil, fmt.Errorf("artifact %s has no versions", id)
	}
	return a, v, nil
}

func summary(a model.Artifact, n int, c Canvas) map[string]any {
	return map[string]any{"id": a.ID, "version": n, "boards": c.Boards}
}

// ---------------------------------------------------------------- tools

func handleCreate(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
	var args struct {
		Title  string      `json:"title"`
		Notes  string      `json:"notes"`
		Boards []boardArgs `json:"boards"`
	}
	if err := json.Unmarshal(in, &args); err != nil {
		return nil, err
	}
	if strings.TrimSpace(args.Title) == "" {
		return nil, errors.New("title is required")
	}
	c := Canvas{Boards: []Board{}, Notes: args.Notes}
	files := map[string][]byte{}
	for _, b := range args.Boards {
		if err := b.apply(&c, files); err != nil {
			return nil, err
		}
	}
	files["canvas.json"] = encode(c)
	art := model.Artifact{Kind: Kind, Title: args.Title, Session: caller,
		Versions: []model.ArtifactVersion{{Files: files, Note: "created"}}}
	if s, ok := h.Sessions().Get(caller); ok && caller != "" {
		art.Project, art.Task = s.Project, s.Task
	}
	out, err := h.Artifacts().Create(ctx, art)
	if err != nil {
		return nil, err
	}
	return summary(out, out.Latest().N, c), nil
}

func handlePut(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
	var args struct {
		ID   string `json:"id"`
		Note string `json:"note"`
		boardArgs
	}
	if err := json.Unmarshal(in, &args); err != nil {
		return nil, err
	}
	_, v, err := load(h, args.ID)
	if err != nil {
		return nil, err
	}
	c, err := decodeCanvas(v.Files)
	if err != nil {
		return nil, err
	}
	files := copyFiles(v.Files)
	if err := args.boardArgs.apply(&c, files); err != nil {
		return nil, err
	}
	files["canvas.json"] = encode(c)
	note := args.Note
	if note == "" {
		note = "put " + args.Name
	}
	out, err := h.Artifacts().Update(ctx, model.ID(args.ID), model.ArtifactVersion{Files: files, Note: note})
	if err != nil {
		return nil, err
	}
	return summary(out, out.Latest().N, c), nil
}

func handleRemove(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
	var args struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(in, &args); err != nil {
		return nil, err
	}
	_, v, err := load(h, args.ID)
	if err != nil {
		return nil, err
	}
	file, err := boardFile(args.Name)
	if err != nil {
		return nil, err
	}
	c, err := decodeCanvas(v.Files)
	if err != nil {
		return nil, err
	}
	i := c.find(file)
	if i < 0 {
		return nil, fmt.Errorf("board %s not found", args.Name)
	}
	c.Boards = append(c.Boards[:i], c.Boards[i+1:]...)
	files := copyFiles(v.Files)
	delete(files, file)
	files["canvas.json"] = encode(c)
	out, err := h.Artifacts().Update(ctx, model.ID(args.ID), model.ArtifactVersion{Files: files, Note: "remove " + args.Name})
	if err != nil {
		return nil, err
	}
	return summary(out, out.Latest().N, c), nil
}

func handleGet(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
	var args struct {
		ID          string `json:"id"`
		Version     int    `json:"version"`
		IncludeHTML bool   `json:"include_html"`
	}
	if err := json.Unmarshal(in, &args); err != nil {
		return nil, err
	}
	a, v, err := load(h, args.ID)
	if err != nil {
		return nil, err
	}
	if args.Version > 0 {
		if args.Version > len(a.Versions) {
			return nil, fmt.Errorf("version %d does not exist (latest %d)", args.Version, len(a.Versions))
		}
		v = &a.Versions[args.Version-1]
	}
	c, err := decodeCanvas(v.Files)
	if err != nil {
		return nil, err
	}
	out := summary(a, v.N, c)
	out["title"] = a.Title
	out["notes"] = c.Notes
	var unsent []model.Comment
	for _, cm := range a.Comments {
		if !cm.Sent {
			unsent = append(unsent, cm)
		}
	}
	out["comments"] = unsent
	if args.IncludeHTML {
		html := map[string]string{}
		names := make([]string, 0)
		for _, b := range c.Boards {
			names = append(names, b.File)
		}
		sort.Strings(names)
		for _, n := range names {
			html[n] = string(v.Files[n])
		}
		out["html"] = html
	}
	return out, nil
}
