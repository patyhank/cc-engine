package app

import (
	_ "embed"
	"sync"

	"github.com/egoist/mygo/ui"
)

// Version is shown in the logo tooltip; main sets it from -ldflags.
var Version = "dev"

//go:embed logo.svg
var logoSrc string

var (
	logoOnce sync.Once
	logoDoc  *ui.SVG
)

// logoSVG is the pixel-gear icon, parsed with crisp edges so its pixels stay
// sharp (16 px source at 1x, exact multiples at 150%/200% display scaling).
func logoSVG() *ui.SVG {
	logoOnce.Do(func() {
		if d, err := ui.ParseSVG([]byte(logoSrc)); err == nil {
			logoDoc = d
		}
	})
	return logoDoc
}
