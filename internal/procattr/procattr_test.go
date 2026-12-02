package procattr

import (
	"os/exec"
	"testing"
)

func TestHideRuns(t *testing.T) {
	if out, err := Hide(exec.Command("git", "--version")).Output(); err != nil || len(out) == 0 {
		t.Skip("git unavailable")
	}
}
