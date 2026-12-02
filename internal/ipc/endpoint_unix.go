//go:build !windows

package ipc

import (
	"context"
	"net"
	"os"
	"path/filepath"

	"github.com/patyhank/cc-engine/internal/paths"
)

// Endpoint is the unix socket path.
func Endpoint() string { return filepath.Join(paths.Home(), "ipc.sock") }

func listen() (net.Listener, error) {
	_ = os.MkdirAll(paths.Home(), 0o755)
	_ = os.Remove(Endpoint()) // stale socket: Serve checked nobody answers
	ln, err := net.Listen("unix", Endpoint())
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(Endpoint(), 0o600)
	return ln, nil
}

func dialRaw(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", Endpoint())
}
