//go:build !windows

// Package procattr sets process attributes for children of the GUI.
package procattr

import "os/exec"

// Hide is a no-op off Windows.
func Hide(cmd *exec.Cmd) *exec.Cmd { return cmd }
