//go:build windows

package main

import (
	"context"
	"os/signal"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/windows/svc"
)

const windowsServiceName = "sekiweb"

type winService struct {
	run func(ctx context.Context, notifyReady func(string, func(context.Context) error)) error
}

func (s *winService) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stopping atomic.Bool
	errCh := make(chan error, 1)
	go func() {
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
				<-errCh
				status <- svc.Status{State: svc.Stopped}
				return false, 0
			}
		case err := <-errCh:
			stopping.Store(true)
			status <- svc.Status{State: svc.Stopped}
			if err != nil {
				return false, 1
			}
			return false, 0
		}
	}
}

func runService(foreground bool, run func(ctx context.Context, notifyReady func(string, func(context.Context) error)) error) error {
	if !foreground {
		isSvc, err := svc.IsWindowsService()
		if err == nil && isSvc {
			return svc.Run(windowsServiceName, &winService{run: run})
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return run(ctx, nil)
}
