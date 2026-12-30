// Package netping provides pure-Go, zero-subprocess IPv4 ICMP echo pings
// (using iphlpapi.dll IcmpSendEcho on Windows so unprivileged service accounts
// require no raw-socket rights, and ICMP datagram/raw sockets on Unix).
package netping

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"
)

const (
	// DefaultTimeout is used when a non-positive timeout is passed to Ping.
	DefaultTimeout = 3 * time.Second
	maxPingTimeout = 30 * time.Second
	icmpEchoType   = 8
	icmpEchoReply  = 0
	icmpHeaderLen  = 8
	icmpPayloadLen = 16
	icmpPacketLen  = icmpHeaderLen + icmpPayloadLen
	bitsPerByte    = 8
	bitsPerWord    = 16
	uint16Mask     = 0xFFFF
)

// Ping sends a single IPv4 ICMP Echo Request to addr and returns the measured
// round-trip latency. Non-IPv4 addresses are rejected fail-closed.
func Ping(ctx context.Context, addr netip.Addr, timeout time.Duration) (time.Duration, error) {
	if !addr.IsValid() {
		return 0, errors.New("netping: invalid IP address")
	}
	addr = addr.Unmap()
	if !addr.Is4() {
		return 0, fmt.Errorf("netping: only IPv4 addresses are supported (got %s)", addr)
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if timeout > maxPingTimeout {
		timeout = maxPingTimeout
	}
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem <= 0 {
			return 0, ctx.Err()
		} else if rem < timeout {
			timeout = rem
		}
	}
	return pingIPv4(ctx, addr.As4(), timeout)
}

func icmpChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(b[i])<<bitsPerByte | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << bitsPerByte
	}
	for sum>>bitsPerWord != 0 {
		sum = (sum & uint16Mask) + (sum >> bitsPerWord)
	}
	return ^uint16(sum)
}
