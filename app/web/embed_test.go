package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

var ref = regexp.MustCompile(`(?:src|href)="([^"#?:]+\.(?:js|css|html))"`)

// Every local script/stylesheet a page references must be embedded, and the
// page set required by the frontend contract must exist.
func TestEmbeddedPages(t *testing.T) {
	pages := []string{"output.html", "cards.html", "panel.html", "renderers/markdown.html", "renderers/html.html",
		"renderers/mermaid.html", "renderers/image.html", "renderers/plan.html", "mock.js"}
	for _, p := range pages {
		if _, err := fs.Stat(FS, p); err != nil {
			t.Fatalf("missing %s: %v", p, err)
		}
	}
	for _, p := range pages {
		if !strings.HasSuffix(p, ".html") {
			continue
		}
		b, err := fs.ReadFile(FS, p)
		if err != nil {
			t.Fatal(err)
		}
		dir := ""
		if i := strings.LastIndex(p, "/"); i >= 0 {
			dir = p[:i+1]
		}
		for _, m := range ref.FindAllStringSubmatch(string(b), -1) {
			target := m[1]
			if strings.HasPrefix(target, "../") {
				target = strings.TrimPrefix(target, "../")
			} else {
				target = dir + target
			}
			if _, err := fs.Stat(FS, target); err != nil {
				t.Errorf("%s references missing %s", p, m[1])
			}
		}
	}
}

// mock.js must stay inert when the real bridge exists.
func TestMockIsGuarded(t *testing.T) {
	b, err := fs.ReadFile(FS, "mock.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "if (w.mygo) return;") {
		t.Fatal("mock.js must return early when window.mygo exists")
	}
}
