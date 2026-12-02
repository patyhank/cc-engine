package app

// MCP management UI wiring: the right-panel "MCP" view (app/web/mcp.html) and
// the per-session plug indicator in the context bar. The data comes from the
// mcp.* bridge methods (internal/mcpconf); until those are registered the
// indicator stays hidden and the page falls back to its own error text.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/patyhank/cc-engine/pkg/model"
)

const mcpTTL = 10 * time.Second

type mcpServerInfo struct {
	Name      string `json:"name"`
	Transport string `json:"transport"`
	Status    string `json:"status"`
}

type mcpEntry struct {
	at       time.Time
	servers  []mcpServerInfo
	ok       bool // the binding answered
	fetching bool
}

var (
	mcpMu    sync.Mutex
	mcpCache = map[model.ID]*mcpEntry{}
)

// mcpSessionServers returns the cached servers of a session and refreshes the
// cache in the background when it is older than mcpTTL.
func (g *gui) mcpSessionServers(id model.ID) ([]mcpServerInfo, bool) {
	mcpMu.Lock()
	defer mcpMu.Unlock()
	e := mcpCache[id]
	if e == nil {
		e = &mcpEntry{}
		mcpCache[id] = e
	}
	if g.bind != nil && !e.fetching && time.Since(e.at) > mcpTTL {
		e.fetching = true
		go g.fetchMCP(id)
	}
	return e.servers, e.ok
}

func (g *gui) fetchMCP(id model.ID) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var list []mcpServerInfo
	raw, err := g.bind.Call(ctx, "mcp.sessionServers", json.RawMessage(`{"session":`+fmt.Sprintf("%q", string(id))+`}`))
	if err == nil {
		var b []byte
		if b, err = json.Marshal(raw); err == nil {
			err = json.Unmarshal(b, &list)
		}
	}
	mcpMu.Lock()
	e := mcpCache[id]
	e.fetching, e.at, e.ok, e.servers = false, time.Now(), err == nil, list
	mcpMu.Unlock()
	g.invalidate()
}

func mcpStatusLabel(s string) string {
	switch strings.ToLower(s) {
	case "", "connected", "ok", "ready":
		return "已連線"
	case "pending", "connecting", "starting":
		return "連線中"
	case "failed", "error":
		return "失敗"
	case "disabled":
		return "已停用"
	case "configured":
		return "已設定"
	case "native":
		return "agent 原生載入"
	case "skipped":
		return "已略過"
	}
	return s
}

// mcpIndicator is the plug icon with the server count of the active session;
// hovering lists the servers, a click opens the MCP view.
func (g *gui) mcpIndicator(c *ui.Context, s *model.Session) {
	list, ok := g.mcpSessionServers(s.ID)
	if !ok {
		return
	}
	col := colDim
	if len(list) > 0 {
		col = colMuted
	}
	tip := []string{"此工作階段沒有 MCP 伺服器 (點擊管理)"}
	if len(list) > 0 {
		tip = []string{fmt.Sprintf("MCP 伺服器 (%d)", len(list))}
	}
	for _, m := range list {
		tip = append(tip, m.Name+"  "+mcpStatusLabel(m.Status))
		if st := strings.ToLower(m.Status); st == "failed" || st == "error" {
			col = colWarn
		}
	}
	e := ui.Row(c.Key("cb-mcp")).Gap(4).Padding(0, 6).Height(z(24)).AlignItems(ui.Center).Radius(4).Label(tip[0])
	if e.Hovered() {
		e.Background(colFlyout)
	}
	e.Children(func() {
		icon(c, "plug", 15, col)
		ui.Text(c, fmt.Sprint(len(list))).TextColor(col).FontSize(z(12))
	})
	e.Tooltip(strings.Join(tip, "\n"))
	if e.Clicked() {
		g.showMCP()
	}
}

// showMCP opens the MCP view of the right panel.
func (g *gui) showMCP() {
	_, views := g.panelTitles()
	for i, v := range views {
		if v == "mcp" {
			g.panelOpen, g.panelTab = true, i
		}
	}
	g.invalidate()
}
