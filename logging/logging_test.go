package logging

import (
	"bytes"
	"context"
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

func TestSyslogRFC5424HeaderSanitizationAndCancelCooldown(t *testing.T) {
	t.Parallel()

	// 1. RFC 5424 §6.2.4/§6.2.5 PRINTUSASCII & length enforcement on APP-NAME / HOSTNAME.
	if got := sanitizeSyslogToken("bad tag\r\n<14>1 forged\x00", defaultSyslogTag, rfc5424MaxAppName); got != "badtag<14>1forged" {
		t.Fatalf("sanitizeSyslogToken injection = %q", got)
	}
	if got := sanitizeSyslogToken("  \r\n\t\x00  ", "-", rfc5424MaxHostname); got != "-" {
		t.Fatalf("sanitizeSyslogToken control-only = %q, want '-'", got)
	}
	if got := sanitizeSyslogToken(strings.Repeat("x", 100), defaultSyslogTag, rfc5424MaxAppName); len(got) != rfc5424MaxAppName {
		t.Fatalf("sanitizeSyslogToken len = %d, want %d", len(got), rfc5424MaxAppName)
	}

	// 2. End-to-end UDP syslog with malicious Tag never injects whitespace/CRLF into header.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer func() { _ = pc.Close() }()

	h, err := NewSyslogHandler(config.SyslogConfig{
		Enabled: true,
		Network: "udp",
		Address: pc.LocalAddr().String(),
		Tag:     "sekid app\r\n<14>1 forged",
	}, slog.LevelInfo)
	if err != nil {
		t.Fatalf("NewSyslogHandler: %v", err)
	}
	defer func() { _ = h.Close() }()
	if strings.ContainsAny(h.tag, " \t\r\n\x00") {
		t.Fatalf("sanitized tag still contains forbidden characters: %q", h.tag)
	}

	// 3. Canceled caller context on dialLocked must NOT poison lastDialFail cooldown.
	h2 := &SyslogHandler{
		network: "tcp",
		address: "127.0.0.1:1",
		state:   &syslogConnState{},
	}
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := h2.dialLocked(canceledCtx); err == nil {
		t.Fatal("expected dialLocked with canceled ctx to fail")
	}
	if !h2.state.lastDialFail.IsZero() {
		t.Fatal("canceled caller context must not trigger shared reconnect cooldown")
	}

	// 4. log/slog.Handler WithAttrs + WithGroup scoping conformity: attributes
	//    attached BEFORE WithGroup must NOT be retroactively prefixed, while
	//    attributes attached AFTER WithGroup and on the record MUST be prefixed,
	//    and NUL bytes in messages/values are sanitized.
	scoped := slog.New(h).With("component", "termproto").WithGroup("db").With("engine", "mssql").WithGroup("")
	scoped.Info("ready\x00now", "host", "sql01")
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1024)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ReadFrom scoped syslog: %v", err)
	}
	msg := string(buf[:n])
	if strings.ContainsRune(msg, '\x00') {
		t.Fatalf("syslog frame must not contain NUL byte: %q", msg)
	}
	if strings.Contains(msg, "db.component=") {
		t.Fatalf("pre-group attr 'component' was retroactively prefixed with 'db.': %q", msg)
	}
	for _, want := range []string{"ready now", " component=termproto", " db.engine=mssql", " db.host=sql01"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("scoped syslog frame missing %q: %q", want, msg)
		}
	}
}
