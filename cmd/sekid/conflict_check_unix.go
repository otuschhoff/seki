//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// detectLocalConflictingProcesses scans /proc/*/comm on Linux/Unix hosts for
// any running process matching configured conflict_processes patterns.
func detectLocalConflictingProcesses(patterns []string) []string {
	if len(patterns) == 0 {
		return nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	selfPID := os.Getpid()
	var found []string
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid == selfPID {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join("/proc", ent.Name(), "comm"))
		if rerr != nil {
			continue
		}
		comm := strings.TrimSpace(string(raw))
		if matchesConflictProcess(comm, patterns) {
			found = append(found, comm+" (pid "+ent.Name()+")")
		}
	}
	return found
}
