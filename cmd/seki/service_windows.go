//go:build windows

package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
)

const (
	defaultWindowsServiceName = "seki"
	winServiceErrorEvent      = 3001
)

func activeWindowsServiceName() string {
	if len(os.Args) > 0 {
		switch strings.ToLower(strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")) {
		case "sekid":
			return "sekid"
		case "sekiweb":
			return "sekiweb"
		}
	}
	return defaultWindowsServiceName
}

type winService struct {
	name string
	run  func(ctx context.Context, notifyReady func(string, func(context.Context) error)) error
}

func reportWindowsServiceError(svcName string, err error) {
	slog.Error("Windows service fatal error", "service", svcName, "err", err)
	if el, openErr := eventlog.Open(svcName); openErr == nil {
		_ = el.Error(winServiceErrorEvent, fmt.Sprintf("%s fatal error: %v", svcName, err))
		_ = el.Close()
	}
}

func (s *winService) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stopping atomic.Bool
	errCh := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				errCh <- fmt.Errorf("panic in %s service: %v\n%s", s.name, rec, string(debug.Stack()))
			}
		}()
		errCh <- s.run(ctx, func(_ string, _ func(context.Context) error) {
			// Guard against sending SERVICE_RUNNING after SCM already
			// transitioned to SERVICE_STOP_PENDING during startup.
			if !stopping.Load() {
				status <- svc.Status{State: svc.Running, Accepts: accepted}
			}
		})
	}()

	for {
		select {
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				stopping.Store(true)
				status <- svc.Status{State: svc.StopPending}
				cancel()
				if err := <-errCh; err != nil {
					reportWindowsServiceError(s.name, err)
				}
				status <- svc.Status{State: svc.Stopped}
				return false, 0
			}
		case err := <-errCh:
			stopping.Store(true)
			if err != nil {
				reportWindowsServiceError(s.name, err)
				status <- svc.Status{State: svc.Stopped}
				return false, 1
			}
			status <- svc.Status{State: svc.Stopped}
			return false, 0
		}
	}
}

func runService(foreground bool, run func(ctx context.Context, notifyReady func(string, func(context.Context) error)) error) error {
	if !foreground {
		isSvc, err := svc.IsWindowsService()
		if err == nil && isSvc {
			name := activeWindowsServiceName()
			return svc.Run(name, &winService{name: name, run: run})
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return run(ctx, nil)
}
