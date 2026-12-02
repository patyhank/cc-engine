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

// frontend serves app/web, answering missing .html pages with a placeholder.
type frontend struct {
	real fs.FS
	mu   sync.Mutex
	fall fstest.MapFS
}

func newFrontend() fs.FS {
	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		sub = fstest.MapFS{}
	}
	return &frontend{real: sub, fall: fstest.MapFS{}}
}

func placeholderPage(name string) []byte {
	return []byte("<!doctype html><meta charset=utf-8><body style=\"margin:0;background:#141414;color:#ADADAD;font:13px 'Segoe UI Variable','Segoe UI',sans-serif;display:grid;place-content:center;height:100vh\">" +
		"<div>" + name + " 尚未提供 (app/web)</div></body>")
}

func (f *frontend) Open(name string) (fs.File, error) {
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
