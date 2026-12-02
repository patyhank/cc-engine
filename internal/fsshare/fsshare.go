// Package fsshare opens files that other programs (agents) write and replace
// while we read them. Go's os.Open on Windows shares only READ|WRITE, never
// DELETE: while we hold such a handle, the agent's atomic rename-over or
// delete of that file fails with a sharing violation (EPERM/EBUSY), which
// can crash the agent mid-turn. Open here shares everything. Still keep the
// handle short-lived.
package fsshare

import (
	"io"
	"os"
)

// Open opens name read-only without blocking rename, delete or writes by
// other processes (FILE_SHARE_READ|WRITE|DELETE on Windows).
func Open(name string) (*os.File, error) { return open(name) }

// ReadFile is os.ReadFile over Open.
func ReadFile(name string) ([]byte, error) {
	f, err := Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	size := 512
	if err == nil && st.Size() < 1<<30 {
		size = int(st.Size()) + 512
	}
	buf := make([]byte, 0, size)
	for {
		if len(buf) == cap(buf) {
			buf = append(buf, 0)[:len(buf)]
		}
		n, err := f.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil {
			if err == io.EOF {
				err = nil
			}
			return buf, err
		}
	}
}
