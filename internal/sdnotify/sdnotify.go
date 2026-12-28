// Package sdnotify implements the pure-Go systemd sd_notify(3) readiness and
// watchdog protocol over NOTIFY_SOCKET with zero external dependencies.
// When not running under systemd (e.g. interactive CLI or Windows), all calls
// are safe no-ops.
package sdnotify

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	envNotifySocket = "NOTIFY_SOCKET"
	envWatchdogUSec = "WATCHDOG_USEC"
	envWatchdogPID  = "WATCHDOG_PID"
	notifyWriteTO   = 2 * time.Second
	maxWatchdogUSec = math.MaxInt64 / int64(time.Microsecond)
)

// Notify sends a raw sd_notify state payload (e.g. "READY=1") to NOTIFY_SOCKET.
// Returns (false, nil) when NOTIFY_SOCKET is unset.
func Notify(state string) (bool, error) {
	sock := os.Getenv(envNotifySocket)
	if sock == "" {
		return false, nil
	}
	if strings.HasPrefix(sock, "@") {
		sock = "\x00" + sock[1:]
	}
	addr := &net.UnixAddr{Name: sock, Net: "unixgram"}
	conn, err := net.DialUnix("unixgram", nil, addr)
	if err != nil {
		return false, fmt.Errorf("sdnotify dial %q: %w", os.Getenv(envNotifySocket), err)
	}
	defer func() { _ = conn.Close() }()

	_ = conn.SetWriteDeadline(time.Now().Add(notifyWriteTO))
	if _, err := conn.Write([]byte(state)); err != nil {
		return false, fmt.Errorf("sdnotify write: %w", err)
	}
	return true, nil
}

// Ready notifies systemd that the service has finished starting up.
func Ready(status string) error {
	payload := "READY=1"
	if status != "" {
		clean := strings.NewReplacer("\r", " ", "\n", " ", "\x00", " ").Replace(status)
		payload += "\nSTATUS=" + clean
	}
	_, err := Notify(payload)
	return err
}

// Stopping notifies systemd that the service is beginning graceful shutdown.
func Stopping() error {
	_, err := Notify("STOPPING=1")
	return err
}

// WatchdogInterval parses WATCHDOG_USEC (respecting WATCHDOG_PID if set) and
// returns half the configured watchdog period as recommended by sd_watchdog_enabled(3).
// Returns 0 if watchdog notifications are not enabled for this process.
func WatchdogInterval() time.Duration {
	if os.Getenv(envNotifySocket) == "" {
		return 0
	}
	if pidStr := os.Getenv(envWatchdogPID); pidStr != "" {
		pid, err := strconv.Atoi(pidStr)
		if err != nil || pid != os.Getpid() {
			return 0
		}
	}
	usecStr := os.Getenv(envWatchdogUSec)
	if usecStr == "" {
		return 0
	}
	usec, err := strconv.ParseInt(usecStr, 10, 64)
	if err != nil || usec <= 0 {
		return 0
	}
	if usec > maxWatchdogUSec {
		usec = maxWatchdogUSec
	}
	const watchdogIntervalDivisor = 2
	half := max(time.Duration(usec)*time.Microsecond/watchdogIntervalDivisor, time.Millisecond)
	return half
}

// StartWatchdog launches a background goroutine sending WATCHDOG=1 at half the
// systemd WatchdogSec interval. Returns an idempotent stop function.
func StartWatchdog(ctx context.Context, logger *slog.Logger) func() {
	return StartWatchdogWithCheck(ctx, logger, nil)
}

// StartWatchdogWithCheck launches a background goroutine sending WATCHDOG=1 at
// half the systemd WatchdogSec interval, gated by an optional liveness check.
// If check returns a non-nil error (or panics), WATCHDOG=1 is withheld and a
// warning is logged so systemd can restart a wedged daemon.
func StartWatchdogWithCheck(ctx context.Context, logger *slog.Logger, check func(context.Context) error) func() {
	interval := WatchdogInterval()
	if interval <= 0 {
		return func() {}
	}
	if logger == nil {
		logger = slog.Default()
	}

	wdCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				logger.ErrorContext(wdCtx, "panic recovered in systemd watchdog loop", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-wdCtx.Done():
				return
			case <-ticker.C:
				if err := runWatchdogCheck(wdCtx, check); err != nil {
					logger.WarnContext(wdCtx, "systemd watchdog liveness check failed; withholding WATCHDOG=1", "err", err)
					continue
				}
				if _, err := Notify("WATCHDOG=1"); err != nil {
					logger.WarnContext(wdCtx, "systemd watchdog notify failed", "err", err)
				}
			}
		}
	})

	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			wg.Wait()
		})
	}
}

func runWatchdogCheck(ctx context.Context, check func(context.Context) error) (err error) {
	if check == nil {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("watchdog liveness check panic: %v", r)
		}
	}()
	return check(ctx)
}
