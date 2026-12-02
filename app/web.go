package app

import (
	"embed"
	"io/fs"
	"strings"
	"sync"
	"testing/fstest"
)

// web holds the pages written by the web owner (output.html, panel.html,
// ext.html, ...). Only README.md may exist at first: the embed pattern
// compiles either way and missing pages get a placeholder.
//
//go:embed web
var webFS embed.FS

// extAssets serves extension web assets (exthost.Manager.Asset).
type extAssets interface {
	Asset(ext, area, id, name string) ([]byte, bool)
}

// frontend serves app/web, answering missing .html pages with a placeholder
// and the extensions' panels, tabs and artifact renderers under
//
//	/ext/<extension id>/panel/<view id>/<file>
//	/ext/<extension id>/kind/<artifact kind>/<file>
type frontend struct {
	real fs.FS
	ext  extAssets
	mu   sync.Mutex
	fall fstest.MapFS
}

func newFrontend(ext extAssets) fs.FS {
	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		sub = fstest.MapFS{}
	}
	return &frontend{real: sub, ext: ext, fall: fstest.MapFS{}}
}

// extFile resolves an ext/... path to the extension's asset.
func (f *frontend) extFile(name string) (fs.File, error) {
	parts := strings.SplitN(strings.TrimPrefix(name, "ext/"), "/", 4)
	if f.ext == nil || len(parts) < 3 {
		return nil, fs.ErrNotExist
	}
	// http.FileServer redirects ".../index.html" to the directory and then
	// opens "<dir>/index.html": answer the directory itself so that works.
	if len(parts) == 3 || parts[3] == "" {
		dir := strings.TrimSuffix(name, "/")
		data, ok := f.ext.Asset(parts[0], parts[1], parts[2], "index.html")
		if !ok {
			return nil, fs.ErrNotExist
		}
		return fstest.MapFS{dir + "/index.html": &fstest.MapFile{Data: data}}.Open(dir)
	}
	data, ok := f.ext.Asset(parts[0], parts[1], parts[2], parts[3])
	if !ok {
		return nil, fs.ErrNotExist
	}
	return fstest.MapFS{name: &fstest.MapFile{Data: data}}.Open(name)
}

func placeholderPage(name string) []byte {
	return []byte("<!doctype html><meta charset=utf-8><body style=\"margin:0;background:#141414;color:#ADADAD;font:13px 'Segoe UI Variable','Segoe UI',sans-serif;display:grid;place-content:center;height:100vh\">" +
		"<div>" + name + " 尚未提供 (app/web)</div></body>")
}

func (f *frontend) Open(name string) (fs.File, error) {
	if strings.HasPrefix(name, "ext/") {
		return f.extFile(name)
	}
	file, err := f.real.Open(name)
	if err == nil || !strings.HasSuffix(name, ".html") {
		return file, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.fall[name]; !ok {
		f.fall[name] = &fstest.MapFile{Data: placeholderPage(name)}
	}
	return f.fall.Open(name)
}
