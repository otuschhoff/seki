//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// detectLocalLegacyBridgeProcesses scans /proc/*/comm on Linux/Unix hosts for
// any running LegacyBridge process (e.g. under Wine or native wrapper).
func detectLocalLegacyBridgeProcesses() []string {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var found []string
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(ent.Name()); err != nil {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join("/proc", ent.Name(), "comm"))
		if rerr != nil {
			continue
		}
		comm := strings.TrimSpace(string(raw))
		if isLegacyBridgeProcessName(comm) {
			found = append(found, comm+" (pid "+ent.Name()+")")
		}
	}
	return found
}
