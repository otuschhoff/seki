//go:build !windows

package main

import (
	"context"
	"log/slog"
	"os/signal"
	"syscall"

	"github.com/otuschhoff/seki/internal/sdnotify"
)

func runService(foreground bool, run func(ctx context.Context, notifyReady func(string)) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if foreground {
		return run(ctx, nil)
	}

	var stopWatchdog func()
	notifyReady := func(status string) {
		logger := slog.Default()
		if err := sdnotify.Ready(status); err != nil {
			logger.Warn("systemd READY=1 notification failed", "err", err)
		}
		stopWatchdog = sdnotify.StartWatchdog(ctx, logger)
	}

	err := run(ctx, notifyReady)
	if stopWatchdog != nil {
		stopWatchdog()
	}
	if serr := sdnotify.Stopping(); serr != nil {
		slog.Default().Warn("systemd STOPPING=1 notification failed", "err", serr)
	}
	return err
}
