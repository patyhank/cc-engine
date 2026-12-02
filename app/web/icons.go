package web

import (
	"bytes"
	"encoding/json"
)

// Icons returns the shared icon set (icons.js): name -> inner SVG markup on a
// 24x24 viewBox, stroked with currentColor. The native UI and the pages use
// the same source.
func Icons() map[string]string {
	b, err := FS.ReadFile("icons.js")
	if err != nil {
		return nil
	}
	i := bytes.IndexByte(b, '{')
	j := bytes.LastIndexByte(b, '}')
	if i < 0 || j < i {
		return nil
	}
	var m map[string]string
	if json.Unmarshal(b[i:j+1], &m) != nil {
		return nil
	}
	return m
}
