package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

func TestRunDaemonWithControlIPC(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.UDPListen = "127.0.0.1:0"
	cfg.HelperListen = "127.0.0.1:0"
	cfg.AppPush.Enabled = false
	cfg.DataDir = tmp
	cfg.StagingDir = tmp
	cfg.ControlSocket = filepath.Join(tmp, "sekid.sock")

	cfgPath := filepath.Join(tmp, "seki.json")
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal cfg: %v", err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("write cfg: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	readyCh := make(chan string, 1)
	errCh := make(chan error, 1)

	go func() {
		errCh <- runDaemon(ctx, daemonFlags{
			cfgPath:    cfgPath,
			foreground: true,
			logLevel:   "info",
			logFormat:  "text",
		}, func(status string, check func(context.Context) error) {
			if check == nil || check(ctx) != nil {
				t.Errorf("expected passing liveness check at ready")
			}
			readyCh <- status
		})
	}()

	select {
	case <-readyCh:
	case err := <-errCh:
		t.Fatalf("runDaemon exited early: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for sekid ready")
	}

	cli := control.NewClient(cfg.ControlSocket)
	ping, err := cli.Ping(context.Background())
	if err != nil {
		cancel()
		t.Fatalf("Ping: %v", err)
	}
	if ping.Status != "ok" || ping.ClientName != cfg.ClientName {
		cancel()
		t.Fatalf("unexpected ping: %+v", ping)
	}

	terms, err := cli.ListTerminals(context.Background())
	if err != nil || len(terms) != len(cfg.Terminals) {
		cancel()
		t.Fatalf("ListTerminals: len=%d err=%v", len(terms), err)
	}
	// Verify sekid's EventHub captured startup events and streams them over IPC.
	evCtx, evCancel := context.WithTimeout(context.Background(), 2*time.Second)
	var sawStarted bool
	_ = cli.StreamEvents(evCtx, control.EventStreamOptions{History: 20, MinLevel: "info"}, func(ev control.Event) error {
		if ev.Message == "sekid started" {
			sawStarted = true
			evCancel()
		}
		return nil
	})
	evCancel()
	if !sawStarted {
		cancel()
		t.Fatal("expected EventHub to stream 'sekid started' event")
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runDaemon shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for sekid shutdown")
	}
}
