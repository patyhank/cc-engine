package app

import (
	"sync"

	"github.com/egoist/mygo/ui"
	"github.com/patyhank/cc-engine/app/web"
	"github.com/patyhank/cc-engine/pkg/model"
)

var (
	iconOnce  sync.Once
	iconSrc   map[string]string
	iconCache = map[string]*ui.SVG{}
	iconMu    sync.Mutex
)

// svgIcon returns the named icon of the shared set (app/web/icons.js), or nil.
func svgIcon(name string) *ui.SVG {
	iconOnce.Do(func() { iconSrc = web.Icons() })
	iconMu.Lock()
	defer iconMu.Unlock()
	if s, ok := iconCache[name]; ok {
		return s
	}
	body, ok := iconSrc[name]
	if !ok {
		iconCache[name] = nil
		return nil
	}
	s, err := ui.ParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">` + body + "</svg>"))
	if err != nil {
		s = nil
	}
	iconCache[name] = s
	return s
}

// icon draws a named line icon of the given size in the given color.
func icon(c *ui.Context, name string, size float32, col ui.Color) {
	if s := svgIcon(name); s != nil {
		ui.Icon(c, s).FontSize(z(size)).TextColor(col)
	}
}

var agentIcons = map[model.AgentID]string{
	model.AgentClaude: "asterisk", model.AgentCodex: "code-xml", model.AgentOpenCode: "terminal",
	model.AgentGrok: "zap", model.AgentAgy: "compass",
}

func agentIcon(a model.AgentID) string {
	if n, ok := agentIcons[a]; ok {
		return n
	}
	return "terminal"
}
