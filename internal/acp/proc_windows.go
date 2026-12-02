//go:build windows

package acp

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"github.com/patyhank/cc-engine/internal/procattr"
)

func prepare(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

// killTree ends the process and its children.
func killTree(p *os.Process) {
	if p == nil {
		return
	}
	k := procattr.Hide(exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(p.Pid)))
	prepare(k)
	if k.Run() != nil {
		_ = p.Kill()
	}
}

func shellCommand(line string) (string, []string) { return "cmd", []string{"/C", line} }
