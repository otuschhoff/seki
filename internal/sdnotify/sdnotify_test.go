package sdnotify

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func TestNotifyNoopWithoutEnv(t *testing.T) {
	t.Setenv(envNotifySocket, "")
	sent, err := Notify("READY=1")
	if err != nil || sent {
		t.Fatalf("Notify without env = (%v, %v), want (false, nil)", sent, err)
	}
	if got := WatchdogInterval(); got != 0 {
		t.Fatalf("WatchdogInterval without env = %v, want 0", got)
	}
}

func TestReadyStoppingAndWatchdogOverUnixgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("systemd unixgram notify sockets are unsupported on Windows")
	}
	sockPath := filepath.Join(t.TempDir(), "notify.sock")
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sockPath, Net: "unixgram"})
	if err != nil {
		t.Fatalf("ListenUnixgram: %v", err)
	}
	defer ln.Close()

	t.Setenv(envNotifySocket, sockPath)
	t.Setenv(envWatchdogUSec, "40000") // 40ms -> 20ms heartbeat
	t.Setenv(envWatchdogPID, strconv.Itoa(os.Getpid()))

	if got := WatchdogInterval(); got != 20*time.Millisecond {
		t.Fatalf("WatchdogInterval = %v, want 20ms", got)
	}

	readOne := func() string {
		t.Helper()
		_ = ln.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 256)
		n, err := ln.Read(buf)
		if err != nil {
			t.Fatalf("Read unixgram: %v", err)
		}
		return string(buf[:n])
	}

	if err := Ready("serving STREAM01"); err != nil {
		t.Fatalf("Ready: %v", err)
	}
	if got := readOne(); got != "READY=1\nSTATUS=serving STREAM01" {
		t.Fatalf("Ready payload = %q", got)
	}
	if err := Ready("serving\x00\r\nMAINPID=1"); err != nil {
		t.Fatalf("Ready(sanitized): %v", err)
	}
	if got := readOne(); got != "READY=1\nSTATUS=serving   MAINPID=1" {
		t.Fatalf("Ready sanitized payload = %q, want %q", got, "READY=1\nSTATUS=serving   MAINPID=1")
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	stopWD := StartWatchdog(context.Background(), logger)
	if got := readOne(); got != "WATCHDOG=1" {
		t.Fatalf("Watchdog payload = %q, want WATCHDOG=1", got)
	}
	stopWD()
	stopWD() // idempotent

	if err := Stopping(); err != nil {
		t.Fatalf("Stopping: %v", err)
	}
	if got := readOne(); got != "STOPPING=1" {
		t.Fatalf("Stopping payload = %q, want STOPPING=1", got)
	}

	// Mismatched WATCHDOG_PID must disable watchdog.
	t.Setenv(envWatchdogPID, strconv.Itoa(os.Getpid()+99999))
	if got := WatchdogInterval(); got != 0 {
		t.Fatalf("WatchdogInterval with wrong PID = %v, want 0", got)
	}
}

func TestStartWatchdogWithCheckWithholdsOnFailureOrPanic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("systemd unixgram notify sockets are unsupported on Windows")
	}
	sock := filepath.Join(t.TempDir(), "notify.sock")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatalf("ListenUnixgram: %v", err)
	}
	defer func() { _ = conn.Close() }()

	t.Setenv(envNotifySocket, sock)
	t.Setenv(envWatchdogUSec, "20000") // 20ms -> 10ms interval
	t.Setenv(envWatchdogPID, "")

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	stopWD := StartWatchdogWithCheck(t.Context(), logger, func(context.Context) error {
		panic("wedged subsystem")
	})
	defer stopWD()

	_ = conn.SetReadDeadline(time.Now().Add(60 * time.Millisecond))
	var buf [64]byte
	if n, err := conn.Read(buf[:]); err == nil {
		t.Fatalf("expected WATCHDOG=1 withheld when check panics, got %q", string(buf[:n]))
	}
}
