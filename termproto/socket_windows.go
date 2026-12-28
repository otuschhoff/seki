//go:build windows

package termproto

import (
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// sioUDPConnReset disables Windows WSAECONNRESET (10054) errors reported on
	// subsequent ReadFromUDP calls after an ICMP Port Unreachable from any single
	// offline terminal, preventing spurious read-error log floods on the shared
	// UDP :30464 listener socket.
	sioUDPConnReset  = windows.IOC_IN | windows.IOC_VENDOR | 12
	udpConnResetSize = 4
)

func disableUDPConnReset(conn *net.UDPConn) {
	if conn == nil {
		return
	}
	rawConn, err := conn.SyscallConn()
	if err != nil {
		return
	}
	var (
		flag     uint32 // 0 = FALSE
		bytesRet uint32
	)
	_ = rawConn.Control(func(fd uintptr) {
		_ = windows.WSAIoctl(
			windows.Handle(fd),
			sioUDPConnReset,
			//nolint:gosec // G103: Win32 WSAIoctl requires a byte pointer to the 4-byte BOOL option buffer
			(*byte)(unsafe.Pointer(&flag)),
			udpConnResetSize,
			nil,
			0,
			&bytesRet,
			nil,
			0,
		)
	})
}
