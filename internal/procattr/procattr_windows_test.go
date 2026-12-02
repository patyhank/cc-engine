package procattr

import (
	"os/exec"
	"testing"
)

func TestHideSetsNoWindow(t *testing.T) {
	c := Hide(exec.Command("git", "--version"))
	if c.SysProcAttr == nil || !c.SysProcAttr.HideWindow || c.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("%+v", c.SysProcAttr)
	}
}
