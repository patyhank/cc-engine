package procattr

import (
	"os/exec"
	"runtime"
	"testing"
)

func TestHide(t *testing.T) {
	c := Hide(exec.Command("git", "--version"))
	if runtime.GOOS == "windows" && (c.SysProcAttr == nil || !c.SysProcAttr.HideWindow) {
		t.Fatal("not hidden")
	}
	if out, err := c.Output(); err != nil || len(out) == 0 {
		t.Skip("git unavailable")
	}
}
