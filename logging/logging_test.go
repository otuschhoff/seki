package logging

import (
	"bytes"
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
}
