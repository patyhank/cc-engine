package acp

import (
	"encoding/json"
	"testing"

	"github.com/patyhank/cc-engine/internal/core"
)

func TestMCPServersWire(t *testing.T) {
	in := []core.MCPServer{
		{Name: "cc-engine", Command: "C:/cce.exe", Args: []string{"mcp"}, Env: map[string]string{"B": "2", "A": "1"}},
		{Name: "bare", Command: "x"},
		{Name: "gh", Type: "http", URL: "https://gh", Headers: map[string]string{"Authorization": "Bearer t"}},
		{Name: "old", Type: "sse", URL: "https://sse"},
	}
	var skipped []string
	rec := func(n, _ string) { skipped = append(skipped, n) }

	// No capabilities: http and sse are not sent.
	out := mcpServers(in, AgentCapabilities{}, rec)
	if len(out) != 2 || len(skipped) != 2 || skipped[0] != "gh" || skipped[1] != "old" {
		t.Fatalf("%v %v", out, skipped)
	}
	b, _ := json.Marshal(out)
	want := `[{"name":"cc-engine","command":"C:/cce.exe","args":["mcp"],"env":[{"name":"A","value":"1"},{"name":"B","value":"2"}]},{"name":"bare","command":"x","args":[],"env":[]}]`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}

	// http supported.
	var caps AgentCapabilities
	caps.MCPCapabilities.HTTP = true
	skipped = nil
	out = mcpServers(in, caps, rec)
	if len(out) != 3 || len(skipped) != 1 || skipped[0] != "old" {
		t.Fatalf("%v %v", out, skipped)
	}
	b, _ = json.Marshal(out[2])
	want = `{"type":"http","name":"gh","url":"https://gh","headers":[{"name":"Authorization","value":"Bearer t"}]}`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
}
