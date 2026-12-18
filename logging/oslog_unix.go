//go:build !windows

package logging

import "log/slog"

// newOSLogHandler returns nil on Unix/Linux because systemd captures stderr
// directly into journald (avoiding duplicate log lines). Use LoggingConfig.Syslog
// with network="unix", address="/dev/log" when explicit local syslog is desired.
func newOSLogHandler(_ slog.Level, _ string) (slog.Handler, func() error, error) {
	return nil, nil, nil
}
