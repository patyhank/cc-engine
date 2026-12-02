//go:build !windows

package agents

import "errors"

func junction(src, dst string) error { return errors.New("junctions are Windows-only") }
