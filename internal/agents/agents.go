// Package agents detects agent CLIs (claude, codex, opencode, grok, agy), reports
// login state without reading credentials, lists models, builds zero-footprint
// launch plans (interactive and headless) and runs headless completions.
//
// OWNER: agent "agents". Implements core.Agents. See docs/PLAN.md §0.2, §4.3, §7.
package agents

import "errors"

// ErrNotImplemented is returned by stubs.
var ErrNotImplemented = errors.New("agents: not implemented")
