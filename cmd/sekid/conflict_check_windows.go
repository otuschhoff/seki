//go:build windows

package main

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// detectLocalConflictingProcesses inspects both the local Windows Service
// Control Manager and running Windows processes for any name matching
// configured conflict_processes patterns.
func detectLocalConflictingProcesses(patterns []string) []string {
	if len(patterns) == 0 {
		return nil
	}
	found := detectWindowsServices(patterns)
	return append(found, detectWindowsInteractiveProcesses(patterns)...)
}

func detectWindowsServices(patterns []string) []string {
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
		if !matchesConflictProcess(name, patterns) {
			continue
		}
		s, serr := m.OpenService(name)
		if serr != nil {
			continue
		}
		st, qerr := s.Query()
		_ = s.Close()
		if qerr == nil && (st.State == svc.Running || st.State == svc.StartPending) {
			found = append(found, "windows-service:"+name)
		}
	}
	return found
}

func detectWindowsInteractiveProcesses(patterns []string) []string {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer func() { _ = windows.CloseHandle(snap) }()

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return nil
	}
	selfPID := os.Getpid()
	var found []string
	for {
		if int(pe.ProcessID) != selfPID {
			exe := windows.UTF16ToString(pe.ExeFile[:])
			if matchesConflictProcess(exe, patterns) {
				found = append(found, fmt.Sprintf("windows-process:%s (pid %d)", exe, pe.ProcessID))
			}
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return found
}
