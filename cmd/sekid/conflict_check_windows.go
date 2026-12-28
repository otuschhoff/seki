//go:build windows

package main

import (
	"fmt"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// detectLocalLegacyBridgeProcesses inspects the local Windows Service Control
// Manager for any running or starting LegacyBridge service.
func detectLocalLegacyBridgeProcesses() []string {
	m, err := mgr.Connect()
	if err != nil {
		return nil
	}
	defer func() { _ = m.Disconnect() }()

	names, err := m.ListServices()
	if err != nil {
		return nil
	}
	var found []string
	for _, name := range names {
		if !isLegacyBridgeProcessName(name) {
			continue
		}
		s, serr := m.OpenService(name)
		if serr != nil {
			continue
		}
		st, qerr := s.Query()
		_ = s.Close()
		if qerr == nil && (st.State == svc.Running || st.State == svc.StartPending) {
			found = append(found, fmt.Sprintf("windows-service:%s", name))
		}
	}
	return found
}
