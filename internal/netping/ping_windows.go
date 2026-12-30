//go:build windows

package netping

import (
	"context"
	"encoding/binary"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// ipSuccess is IP_SUCCESS (0) in Win32 ICMP_ECHO_REPLY.Status.
	ipSuccess          = 0
	icmpReplyBufBytes  = 256
	icmpReplyMinStruct = 28 // sizeof(ICMP_ECHO_REPLY) on 32-bit; 40 on 64-bit; 256B comfortably holds both + payload
	msPerSecond        = 1000
)

// icmpEchoReply32 matches the common leading fields of ICMP_ECHO_REPLY /
// ICMP_ECHO_REPLY32 in ipexport.h:
//
//	ULONG Address;        // offset 0
//	ULONG Status;         // offset 4
//	ULONG RoundTripTime;  // offset 8 (milliseconds)
type icmpEchoReplyHeader struct {
	Address       uint32
	Status        uint32
	RoundTripTime uint32
}

func pingIPv4(ctx context.Context, ip4 [4]byte, timeout time.Duration) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	dll := windows.NewLazySystemDLL("iphlpapi.dll")
	procCreate := dll.NewProc("IcmpCreateFile")
	procClose := dll.NewProc("IcmpCloseHandle")
	procSend := dll.NewProc("IcmpSendEcho")

	h, _, err := procCreate.Call()
	if h == 0 || h == uintptr(windows.InvalidHandle) {
		return 0, fmt.Errorf("netping: IcmpCreateFile: %w", err)
	}
	defer func() { _, _, _ = procClose.Call(h) }()

	// IcmpSendEcho takes IPv4 address in network byte order stored in a uint32.
	destAddr := binary.LittleEndian.Uint32(ip4[:])
	payload := [icmpPayloadLen]byte{'s', 'e', 'k', 'i', '-', 'k', 'e', 'e', 'p', 'a', 'l', 'i', 'v', 'e', '0', '1'}
	var replyBuf [icmpReplyBufBytes]byte

	timeoutMS := uint32(max(timeout.Milliseconds(), 1))
	started := time.Now()

	type callRes struct {
		n   uintptr
		err error
	}
	resCh := make(chan callRes, 1)
	go func() {
		//nolint:gosec // G103: Win32 iphlpapi.dll IcmpSendEcho FFI requires raw pointers to stack-allocated payload/reply buffers
		n, _, sendErr := procSend.Call(
			h,
			uintptr(destAddr),
			uintptr(unsafe.Pointer(&payload[0])),
			uintptr(len(payload)),
			0,
			uintptr(unsafe.Pointer(&replyBuf[0])),
			uintptr(len(replyBuf)),
			uintptr(timeoutMS),
		)
		resCh <- callRes{n: n, err: sendErr}
	}()

	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case r := <-resCh:
		elapsed := time.Since(started)
		if r.n == 0 {
			return 0, fmt.Errorf("netping: ICMP echo to %d.%d.%d.%d failed: %w", ip4[0], ip4[1], ip4[2], ip4[3], r.err)
		}
		//nolint:gosec // G103: replyBuf is >= icmpReplyMinStruct bytes and populated by IcmpSendEcho
		hdr := (*icmpEchoReplyHeader)(unsafe.Pointer(&replyBuf[0]))
		if hdr.Status != ipSuccess {
			return 0, fmt.Errorf("netping: ICMP echo to %d.%d.%d.%d status=%d", ip4[0], ip4[1], ip4[2], ip4[3], hdr.Status)
		}
		if hdr.RoundTripTime > 0 && hdr.RoundTripTime < msPerSecond*30 {
			return time.Duration(hdr.RoundTripTime) * time.Millisecond, nil
		}
		return elapsed, nil
	}
}
