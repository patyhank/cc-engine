//go:build windows

package agents

import (
	"os/exec"
	"syscall"
)

// junction creates a directory junction (no privileges needed).
func junction(src, dst string) error {
	cmd := exec.Command("cmd", "/c", "mklink", "/J", dst, src)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return &junctionError{err, string(out)}
	}
	return nil
}

type junctionError struct {
	err error
	out string
}

func (e *junctionError) Error() string { return "mklink /J: " + e.err.Error() + ": " + e.out }
