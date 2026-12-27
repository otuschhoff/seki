//go:build windows

package control

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/Microsoft/go-winio"
)

// DefaultEndpoint returns the default Windows Named Pipe path for sekid.
func DefaultEndpoint() string {
	if env := strings.TrimSpace(os.Getenv(EnvControlSocket)); env != "" {
		return env
	}
	return `\\.\pipe\sekid`
}

func listenIPC(_ context.Context, endpoint string) (net.Listener, error) {
	if strings.TrimSpace(endpoint) == "" {
		endpoint = DefaultEndpoint()
	}
	// Restrict pipe access to Administrators (BA), LocalSystem (SY), and Creator Owner (CO).
	cfg := &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;BA)(A;;GA;;;SY)(A;;GA;;;CO)",
		InputBufferSize:    64 * 1024,
		OutputBufferSize:   64 * 1024,
	}
	ln, err := winio.ListenPipe(endpoint, cfg)
	if err != nil {
		return nil, fmt.Errorf("listen windows named pipe %q: %w", endpoint, err)
	}
	return ln, nil
}

func dialIPC(ctx context.Context, endpoint string) (net.Conn, error) {
	if strings.TrimSpace(endpoint) == "" {
		endpoint = DefaultEndpoint()
	}
	return winio.DialPipeContext(ctx, endpoint)
}

func cleanupIPC(_ string) {}
