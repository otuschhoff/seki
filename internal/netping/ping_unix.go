//go:build !windows

package netping

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

const (
	ipv4MinHeaderLen   = 20
	ipv4IHLMask        = 0x0F
	ipv4HeaderWordSize = 4
	recvBufSize        = 128
	pingSeqNum         = 1
)

func openICMPSocket() (int, bool, error) {
	// Prefer unprivileged Linux ICMP datagram sockets (net.ipv4.ping_group_range)
	// and fall back to SOCK_RAW when CAP_NET_RAW is granted.
	if fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, syscall.IPPROTO_ICMP); err == nil {
		return fd, true, nil
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_ICMP)
	if err != nil {
		return -1, false, fmt.Errorf("netping: open ICMP socket: %w", err)
	}
	return fd, false, nil
}

func matchICMPEchoReply(payload []byte, isDgram bool, id uint16) bool {
	if !isDgram {
		if len(payload) < ipv4MinHeaderLen {
			return false
		}
		ihl := int(payload[0]&ipv4IHLMask) * ipv4HeaderWordSize
		if ihl < ipv4MinHeaderLen || len(payload) < ihl+icmpHeaderLen {
			return false
		}
		payload = payload[ihl:]
	}
	if len(payload) < icmpHeaderLen || payload[0] != icmpEchoReply {
		return false
	}
	if binary.BigEndian.Uint16(payload[6:8]) != pingSeqNum {
		return false
	}
	return isDgram || binary.BigEndian.Uint16(payload[4:6]) == id
}

func pingIPv4(ctx context.Context, ip4 [4]byte, timeout time.Duration) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	fd, isDgram, err := openICMPSocket()
	if err != nil {
		return 0, err
	}
	defer func() { _ = syscall.Close(fd) }()

	id := uint16(os.Getpid() & uint16Mask)
	var pkt [icmpPacketLen]byte
	pkt[0] = icmpEchoType
	binary.BigEndian.PutUint16(pkt[4:6], id)
	binary.BigEndian.PutUint16(pkt[6:8], pingSeqNum)
	copy(pkt[icmpHeaderLen:], "seki-keepalive01")
	binary.BigEndian.PutUint16(pkt[2:4], icmpChecksum(pkt[:]))

	deadline := time.Now().Add(timeout)
	tv := syscall.NsecToTimeval(timeout.Nanoseconds())
	if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv); err != nil {
		return 0, fmt.Errorf("netping: set socket timeout: %w", err)
	}

	started := time.Now()
	if err := syscall.Sendto(fd, pkt[:], 0, &syscall.SockaddrInet4{Addr: ip4}); err != nil {
		return 0, fmt.Errorf("netping: send ICMP echo: %w", err)
	}

	var buf [recvBufSize]byte
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, from, rerr := syscall.Recvfrom(fd, buf[:], 0)
		if rerr != nil {
			if errors.Is(rerr, syscall.EINTR) {
				continue
			}
			return 0, fmt.Errorf("netping: wait ICMP reply: %w", rerr)
		}
		from4, ok := from.(*syscall.SockaddrInet4)
		if ok && from4.Addr == ip4 && matchICMPEchoReply(buf[:n], isDgram, id) {
			return time.Since(started), nil
		}
	}
	return 0, fmt.Errorf("netping: ICMP echo to %d.%d.%d.%d timed out after %s", ip4[0], ip4[1], ip4[2], ip4[3], timeout)
}
