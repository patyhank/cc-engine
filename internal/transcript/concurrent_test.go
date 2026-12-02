package transcript

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/patyhank/cc-engine/pkg/model"
)

// The watcher and hook-driven Ingest calls read the same transcript at
// once; the claude parser's tool map must not be written concurrently
// (it crashed the app with "concurrent map writes").
func TestConcurrentIngestSameSession(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ {
		fmt.Fprintf(f, "{\"type\":\"assistant\",\"timestamp\":\"2026-12-02T00:00:00Z\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"tool_use\",\"id\":\"t%d\",\"name\":\"Read\",\"input\":{}}]}}\n", i)
	}
	f.Close()
	s := New(nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = s.Ingest("s1", model.AgentClaude, p)
				g, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
				fmt.Fprintf(g, "{\"type\":\"assistant\",\"timestamp\":\"2026-12-02T00:00:00Z\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"tool_use\",\"id\":\"x%d-%d\",\"name\":\"Read\",\"input\":{}}]}}\n", j, len(p))
				g.Close()
			}
		}()
	}
	wg.Wait()
}
