package netping

import (
	"context"
	"net/netip"
	"testing"
	"time"
)

func TestICMPChecksumAndInputValidation(t *testing.T) {
	t.Parallel()
	// RFC 1071 round-trip: checksum over packet containing its own checksum must be 0.
	pkt := make([]byte, icmpPacketLen)
	pkt[0] = icmpEchoType
	pkt[5] = 0x42
	pkt[7] = 0x01
	copy(pkt[icmpHeaderLen:], "seki-keepalive01")
	cs := icmpChecksum(pkt)
	pkt[2] = byte(cs >> 8)
	pkt[3] = byte(cs)
	if got := icmpChecksum(pkt); got != 0 {
		t.Fatalf("checksum verification failed: got 0x%04x, want 0", got)
	}

	if _, err := Ping(t.Context(), netip.Addr{}, time.Second); err == nil {
		t.Fatal("expected error for invalid IP")
	}
	if _, err := Ping(t.Context(), netip.MustParseAddr("::1"), time.Second); err == nil {
		t.Fatal("expected error for IPv6 address")
	}

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Ping(canceledCtx, netip.MustParseAddr("127.0.0.1"), time.Second); err == nil {
		t.Fatal("expected error for canceled context")
	}
}
