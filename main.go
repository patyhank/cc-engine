// Command cc-engine is a single executable.
//
// With no arguments it opens the GUI (single instance). Agents call two hidden
// relay entry points that are not a user-facing CLI:
//
//	cc-engine mcp  [--session <id>]   stdio MCP server, relays to the GUI
//	cc-engine hook <agent> <event>    hook relay: stdin JSON -> GUI (or inbox)
//	cc-engine statusline <agent>      statusLine relay: prints a short text, JSON -> GUI usage meters
package main

import (
	"fmt"
	"os"

	"github.com/patyhank/cc-engine/app"
	"github.com/patyhank/cc-engine/internal/crashlog"
	"github.com/patyhank/cc-engine/internal/relay"
)

var (
	version = "dev" // set by -ldflags in Taskfile.yml
	commit  = ""
)

func main() {
	defer crashlog.Recover() // a panic reaches ~/.cce/logs before the process dies
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "mcp", "hook", "statusline":
			if _, err := crashlog.Setup("relay"); err != nil {
				fmt.Fprintln(os.Stderr, "cc-engine: log:", err)
			}
		}
		switch os.Args[1] {
		case "mcp":
			exit(relay.RunMCP(os.Args[2:]))
		case "hook":
			exit(relay.RunHook(os.Args[2:]))
		case "statusline":
			exit(relay.RunStatusLine(os.Args[2:]))
		}
	}
	if _, err := crashlog.Setup("cc-engine"); err != nil {
		fmt.Fprintln(os.Stderr, "cc-engine: log:", err)
	}
	app.Version = version
	exit(app.Run())
}

func exit(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "cc-engine:", err)
		os.Exit(1)
	}
	os.Exit(0)
}
