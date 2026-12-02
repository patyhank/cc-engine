// Package relay implements the two hidden entry points agents call:
// "cc-engine mcp" (stdio MCP server) and "cc-engine hook <agent> <event>".
// They only forward to the running GUI over internal/ipc; hook events are
// appended to ~/.cce/inbox.jsonl when the GUI is not running, MCP calls that
// need the GUI launch it.
//
// OWNER: agent "bridge". See docs/PLAN.md §1, §2.1, §7.
package relay

import "errors"

var errTODO = errors.New("relay: not implemented")

// RunMCP serves MCP over stdio. args: [--session <id>].
func RunMCP(args []string) error { return errTODO }

// RunHook relays one hook event. args: <agent> <event>.
func RunHook(args []string) error { return errTODO }
