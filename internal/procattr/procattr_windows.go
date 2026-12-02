//go:build windows

package procattr

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

// Hide keeps a console child of the GUI process from opening a console
// window (git, gh, cmd /c, taskkill, ...). Flags already set are kept.
func Hide(cmd *exec.Cmd) *exec.Cmd {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
	return cmd
}
