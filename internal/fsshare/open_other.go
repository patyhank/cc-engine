//go:build !windows

package fsshare

import "os"

func open(name string) (*os.File, error) { return os.Open(name) }
