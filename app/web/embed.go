// Package web exposes the frontend pages for embedding into the GUI binary.
//
// OWNER: agent "web".
package web

import (
	"embed"
	"io/fs"
)

// FS holds output.html, panel.html, the renderers/ pages and shared assets.
//
//go:embed *.html *.css *.js renderers vendor fonts
var FS embed.FS

// Sub returns FS rooted at the pages (it never fails for the embedded layout).
func Sub() fs.FS { return FS }
