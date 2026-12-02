package agents

import (
	"errors"
	"os"
)

// linkPath makes dst point at src without copying: a symlink first, then (on
// Windows, where symlinks may need privileges) a directory junction or a file
// hard link.
func linkPath(src, dst string, isDir bool) error {
	err := os.Symlink(src, dst)
	if err == nil {
		return nil
	}
	if isDir {
		if jerr := junction(src, dst); jerr == nil {
			return nil
		} else {
			return errors.Join(err, jerr)
		}
	}
	if lerr := os.Link(src, dst); lerr == nil {
		return nil
	} else {
		return errors.Join(err, lerr)
	}
}
