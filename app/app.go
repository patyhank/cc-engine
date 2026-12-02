// Package app is the GUI: MyGo native UI with title-bar tabs (one per
// session, Windows Terminal style), the output pane (top), the native PTY
// terminal (bottom, libghostty via plugins/terminal), the right panel
// (artifacts / tasks / extension views, a WebView) and the status bar.
//
// OWNER: agent "app". See docs/PLAN.md §1.8 and the design canvas.
package app

import "errors"

// Run opens the GUI (single instance) and blocks until it quits.
func Run() error { return errors.New("app: not implemented") }
