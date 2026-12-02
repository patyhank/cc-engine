package agents

import (
	"os"
	"os/exec"
	"path/filepath"
)

// lookPathFallback is exec.LookPath, then a few well-known install dirs. A GUI
// started before a CLI was installed (or from a shell with a stale PATH) does
// not see the CLI's PATH entry, but the CLI is installed all the same.
func lookPathFallback(file string) (string, error) {
	p, err := exec.LookPath(file)
	if err == nil {
		return p, nil
	}
	return lookPathIn(file, fallbackDirs(file))
}

// lookPathIn searches dirs for an executable named file (exec.LookPath rules).
func lookPathIn(file string, dirs []string) (string, error) {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if p, e := exec.LookPath(filepath.Join(d, file)); e == nil {
			return p, nil
		}
	}
	return "", err0(file)
}

func err0(file string) error { return &exec.Error{Name: file, Err: exec.ErrNotFound} }

func fallbackDirs(file string) []string {
	var dirs []string
	if la := os.Getenv("LOCALAPPDATA"); la != "" {
		dirs = append(dirs, filepath.Join(la, file, "bin")) // e.g. %LOCALAPPDATA%\agy\bin
	}
	if h, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(h, ".local", "bin"), filepath.Join(h, "."+file, "bin"))
	}
	return dirs
}
