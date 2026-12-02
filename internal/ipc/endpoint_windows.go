//go:build windows

package ipc

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"net"
	"os"
	"os/user"
	"strings"

	"github.com/Microsoft/go-winio"
	"github.com/patyhank/cc-engine/internal/paths"
)

// Endpoint is the named pipe path. CCE_HOME (tests) gets its own pipe.
func Endpoint() string {
	name := os.Getenv("USERNAME")
	if u, err := user.Current(); err == nil && u.Username != "" {
		name = u.Username
	}
	if i := strings.LastIndexByte(name, '\\'); i >= 0 {
		name = name[i+1:]
	}
	var b strings.Builder
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	p := `\\.\pipe\cc-engine-` + b.String()
	if os.Getenv("CCE_HOME") != "" {
		h := sha1.Sum([]byte(strings.ToLower(paths.Home())))
		p += "-" + hex.EncodeToString(h[:4])
	}
	return p
}

func listen() (net.Listener, error) {
	return winio.ListenPipe(Endpoint(), nil)
}

func dialRaw(ctx context.Context) (net.Conn, error) {
	return winio.DialPipeContext(ctx, Endpoint())
}
