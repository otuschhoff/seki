package logging

import (
	"bytes"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
)

func TestSetupWithUDPSyslog(t *testing.T) {
	t.Parallel()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer pc.Close()

	var console bytes.Buffer
	logger, cleanup, err := Setup(config.LoggingConfig{
		Level:  "debug",
		Format: "json",
		OSLog:  true,
		Syslog: config.SyslogConfig{
			Enabled:  true,
			Network:  "udp",
			Address:  pc.LocalAddr().String(),
			Tag:      "sekid-test",
			Facility: "local0",
		},
	}, &console)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer func() { _ = cleanup() }()

	logger.With("component", "unit").Warn("terminal offline", "tid", "0100")

	if !strings.Contains(console.String(), "terminal offline") {
		t.Fatalf("expected console output, got: %s", console.String())
	}

	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1024)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ReadFrom syslog: %v", err)
	}
	msg := string(buf[:n])
	// local0 (16)*8 + warn (4) = 132
	if !strings.HasPrefix(msg, "<132>1 ") || !strings.Contains(msg, "sekid-test") || !strings.Contains(msg, "tid=0100") {
		t.Fatalf("unexpected RFC5424 syslog frame: %q", msg)
	}

	// Verify CR/LF injection in message or attributes is neutralized and inline slog.Group expands cleanly.
	logger.Error("line1\r\nforged", "detail", "a\nb\rc", slog.Group("db", "host", "sql01", "port", 1433))
	n, _, err = pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ReadFrom syslog sanitized: %v", err)
	}
	sanitized := string(buf[:n])
	if strings.ContainsAny(sanitized, "\r\n") {
		t.Fatalf("syslog frame must not contain raw CR/LF: %q", sanitized)
	}
	if !strings.Contains(sanitized, "line1  forged") || !strings.Contains(sanitized, "detail=a b c") || !strings.Contains(sanitized, "db.host=sql01 db.port=1433") {
		t.Fatalf("unexpected sanitized syslog frame: %q", sanitized)
	}
}
