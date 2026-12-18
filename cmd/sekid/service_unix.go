//go:build !windows

package main

import (
	"context"
	"log/slog"
	"os/signal"
	"syscall"

	"github.com/otuschhoff/seki/internal/sdnotify"
)

func runService(run func(ctx context.Context, notifyReady func(string)) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var stopWatchdog func()
	notifyReady := func(status string) {
		_ = sdnotify.Ready(status)
		stopWatchdog = sdnotify.StartWatchdog(ctx, slog.Default())
	}

	err := run(ctx, notifyReady)
	if stopWatchdog != nil {
		stopWatchdog()
	}
	_ = sdnotify.Stopping()
	return err
}
