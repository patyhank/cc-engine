package rootcause

import _ "embed"

//go:embed panel/index.html
var panelHTML []byte

func panelAssets() map[string][]byte { return map[string][]byte{"index.html": panelHTML} }
