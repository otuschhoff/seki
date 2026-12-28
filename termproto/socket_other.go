//go:build !windows

package TermProto

import "net"

func disableUDPConnReset(_ *net.UDPConn) {}
