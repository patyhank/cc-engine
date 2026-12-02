package app

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/egoist/mygo"
)

type oneAsset struct{}

func (oneAsset) Asset(ext, area, id, name string) ([]byte, bool) {
	if ext == "ext.rootcause" && area == "panel" && id == "rootcause" && name == "index.html" {
		return []byte("<!doctype html><title>rc</title>ROOTCAUSE"), true
	}
	return nil, false
}

// An extension entry named index.html must not fall back to the app's
// placeholder (http.FileServer redirects .../index.html to the directory).
func TestExtIndexEntryServed(t *testing.T) {
	h := mygo.FileServer(newFrontend(oneAsset{}))
	for _, p := range []string{"/ext/ext.rootcause/panel/rootcause/index.html", "/ext/ext.rootcause/panel/rootcause/"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p+"?project=x", nil))
		if rec.Code == 301 || rec.Code == 302 {
			loc, _, _ := strings.Cut(rec.Header().Get("Location"), "?")
			if !strings.HasSuffix(loc, "/") {
				t.Fatalf("%s: odd redirect %q", p, loc)
			}
			continue
		}
		b, _ := io.ReadAll(rec.Body)
		if !strings.Contains(string(b), "ROOTCAUSE") {
			t.Fatalf("%s: got %d %q", p, rec.Code, b)
		}
	}
}
