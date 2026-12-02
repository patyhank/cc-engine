//go:build !windows

package acp

import (
	"os"
	"os/exec"
	"syscall"
)

func prepare(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// killTree ends the process group.
func killTree(p *os.Process) {
	if p == nil {
		return
	}
	if syscall.Kill(-p.Pid, syscall.SIGKILL) != nil {
		_ = p.Kill()
	}
}

func shellCommand(line string) (string, []string) { return "sh", []string{"-c", line} }
