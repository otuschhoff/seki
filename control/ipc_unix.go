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

const (
	socketFilePerm    = 0o660
	systemSocketDir   = "/run/seki"
	defaultSocketName = "sekid.sock"
)

// DefaultEndpoint returns the default local Unix domain socket path for sekid.
// Resolution order:
//  1. SEKI_CONTROL_SOCKET environment variable
//  2. /run/seki/sekid.sock when running under systemd (RuntimeDirectory=seki) or as root
//  3. $XDG_RUNTIME_DIR/sekid.sock for interactive non-root user sessions
//  4. $TMPDIR/seki-<uid>/sekid.sock per-user fallback (avoids shared /tmp socket collisions)
func DefaultEndpoint() string {
	if env := strings.TrimSpace(os.Getenv(EnvControlSocket)); env != "" {
		return env
	}
	if info, err := os.Stat(systemSocketDir); (err == nil && info.IsDir()) || os.Geteuid() == 0 {
		return filepath.Join(systemSocketDir, defaultSocketName)
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		return filepath.Join(xdg, defaultSocketName)
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("seki-%d", os.Getuid()), defaultSocketName)
}

func listenIPC(ctx context.Context, endpoint string, _ []string) (net.Listener, error) {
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
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", endpoint)
	if err != nil {
		return nil, fmt.Errorf("listen unix socket %q: %w", endpoint, err)
	}
	//nolint:gosec // G302: 0660 allows group-scoped sekictl operators (seki group) to connect over Unix IPC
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
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", endpoint)
	if err != nil {
		return nil, fmt.Errorf("dial unix control socket %q: %w", endpoint, err)
	}
	return conn, nil
}

func cleanupIPC(endpoint string) {
	if endpoint == "" {
		return
	}
	// Only remove actual Unix domain sockets so cleanupIPC can never unlink an
	// unrelated regular file or symlink if Start() failed on a non-socket path.
	if info, err := os.Lstat(endpoint); err == nil && info.Mode()&os.ModeSocket != 0 {
		_ = os.Remove(endpoint)
	}
}
