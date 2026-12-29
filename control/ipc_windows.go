//go:build windows

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

const (
	winPipePrefix      = `\\.\pipe\`
	winPipeSlashPrefix = "//./pipe/"
	winPipeHashHexLen  = 16
)

// DefaultEndpoint returns the default Windows Named Pipe path for sekid.
func DefaultEndpoint() string {
	if env := strings.TrimSpace(os.Getenv(EnvControlSocket)); env != "" {
		return env
	}
	return `\\.\pipe\sekid`
}

// normalizeWindowsPipeEndpoint ensures endpoint uses the Windows Named Pipe
// namespace (`\\.\pipe\<name>`). Explicit pipe names are preserved unchanged;
// filesystem socket paths (such as temp paths in cross-platform tests or
// migrated Unix configs) are deterministically mapped to an isolated pipe name.
func normalizeWindowsPipeEndpoint(endpoint string) string {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		ep = DefaultEndpoint()
	}
	lower := strings.ToLower(ep)
	if strings.HasPrefix(lower, winPipePrefix) || strings.HasPrefix(lower, winPipeSlashPrefix) {
		return ep
	}
	sum := sha256.Sum256([]byte(lower))
	return winPipePrefix + "seki-" + hex.EncodeToString(sum[:])[:winPipeHashHexLen]
}

func lookupWindowsAccountSID(account string) (string, error) {
	sid, _, _, err := windows.LookupSID("", account)
	if err != nil {
		return "", fmt.Errorf("LookupSID(%q): %w", account, err)
	}
	return sid.String(), nil
}

func listenIPC(_ context.Context, endpoint string, allowedAccounts []string) (net.Listener, error) {
	pipePath := normalizeWindowsPipeEndpoint(endpoint)
	sddl, err := buildWindowsPipeSDDL(allowedAccounts, lookupWindowsAccountSID)
	if err != nil {
		return nil, fmt.Errorf("build windows named pipe ACL for %q: %w", pipePath, err)
	}
	cfg := &winio.PipeConfig{
		SecurityDescriptor: sddl,
		InputBufferSize:    64 * 1024,
		OutputBufferSize:   64 * 1024,
	}
	ln, err := winio.ListenPipe(pipePath, cfg)
	if err != nil {
		return nil, fmt.Errorf("listen windows named pipe %q: %w", pipePath, err)
	}
	return ln, nil
}

func dialIPC(ctx context.Context, endpoint string) (net.Conn, error) {
	pipePath := normalizeWindowsPipeEndpoint(endpoint)
	return winio.DialPipeContext(ctx, pipePath)
}

func cleanupIPC(_ string) {}
