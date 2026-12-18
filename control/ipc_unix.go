//go:build !windows

package control

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/otuschhoff/seki/internal/fsutil"
)

const socketFilePerm = 0o660

// DefaultEndpoint returns the default local Unix domain socket path for sekid.
func DefaultEndpoint() string {
	if env := strings.TrimSpace(os.Getenv(EnvControlSocket)); env != "" {
		return env
	}
	return "/run/seki/sekid.sock"
}

func listenIPC(endpoint string) (net.Listener, error) {
	if strings.TrimSpace(endpoint) == "" {
		endpoint = DefaultEndpoint()
	}
	dir := filepath.Dir(endpoint)
	if err := os.MkdirAll(dir, fsutil.DirPerm); err != nil {
		return nil, fmt.Errorf("create control socket dir %q: %w", dir, err)
	}
	// Remove stale socket file from a prior crashed daemon.
	if info, err := os.Lstat(endpoint); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("control socket path %q exists and is not a socket", endpoint)
		}
		if err := os.Remove(endpoint); err != nil {
			return nil, fmt.Errorf("remove stale control socket %q: %w", endpoint, err)
		}
	}
	ln, err := net.Listen("unix", endpoint)
	if err != nil {
		return nil, fmt.Errorf("listen unix socket %q: %w", endpoint, err)
	}
	if err := os.Chmod(endpoint, socketFilePerm); err != nil {
		_ = ln.Close()
		_ = os.Remove(endpoint)
		return nil, fmt.Errorf("chmod control socket %q: %w", endpoint, err)
	}
	return ln, nil
}

func dialIPC(ctx context.Context, endpoint string) (net.Conn, error) {
	if strings.TrimSpace(endpoint) == "" {
		endpoint = DefaultEndpoint()
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", endpoint)
}

func cleanupIPC(endpoint string) {
	if endpoint != "" {
		_ = os.Remove(endpoint)
	}
}
