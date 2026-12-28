//go:build !windows

package termproto

import "net"

func disableUDPConnReset(_ *net.UDPConn) {}
