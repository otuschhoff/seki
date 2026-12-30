package seki

import (
	"context"
	"fmt"
	"net/netip"
	"runtime/debug"
	"sync"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/internal/netping"
	"github.com/otuschhoff/seki/termproto"
)

const maxKeepaliveConcurrency = 16

// PingTerminalICMP sends a single IPv4 ICMP Echo Request to ipStr and returns
// the measured RTT. Safe to run in all operating modes including read-only.
func (d *Daemon) PingTerminalICMP(ctx context.Context, ipStr string) (time.Duration, error) {
	addr, err := netip.ParseAddr(ipStr)
	if err != nil {
		return 0, fmt.Errorf("parse terminal IP %q: %w", ipStr, err)
	}
	timeout := d.Config().Keepalive.EffectiveTimeout()
	rtt, err := netping.Ping(ctx, addr, timeout)
	if err != nil {
		return 0, fmt.Errorf("icmp ping %s: %w", ipStr, err)
	}
	return rtt, nil
}

func (d *Daemon) startKeepaliveLocked(ctx context.Context) {
	if !d.cfg.Keepalive.Enabled {
		return
	}
	kCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	d.keepaliveCancel = cancel
	d.keepaliveWg.Go(func() {
		d.keepaliveLoop(kCtx)
	})
	d.logger.InfoContext(ctx, "terminal keepalive watchdog started",
		"interval", d.cfg.Keepalive.EffectiveInterval().String(),
		"only_when_offline", d.cfg.Keepalive.EffectiveOnlyWhenOffline(),
		"icmp", d.cfg.Keepalive.EffectiveICMP(),
		"t8_probe", d.cfg.Keepalive.EffectiveT8Probe(),
	)
}

func (d *Daemon) stopKeepalive() {
	d.mu.Lock()
	cancel := d.keepaliveCancel
	d.keepaliveCancel = nil
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	d.keepaliveWg.Wait()
}

func (d *Daemon) keepaliveLoop(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			d.logger.ErrorContext(ctx, "panic recovered in terminal keepalive loop", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	interval := d.Config().Keepalive.EffectiveInterval()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.runKeepaliveTick(ctx)
		}
	}
}

func (d *Daemon) runKeepaliveTick(ctx context.Context) {
	cfg := d.Config()
	ka := cfg.Keepalive
	if !ka.Enabled {
		return
	}
	onlyOffline := ka.EffectiveOnlyWhenOffline()
	doICMP := ka.EffectiveICMP()
	doT8 := ka.EffectiveT8Probe() && d.TerminalMode() != config.TerminalModeReadOnly
	timeout := ka.EffectiveTimeout()

	healthByTID := make(map[string]termproto.TerminalHealth, len(cfg.Terminals))
	for _, h := range d.Health() {
		healthByTID[h.TerminalID] = h
	}

	sem := make(chan struct{}, maxKeepaliveConcurrency)
	var wg sync.WaitGroup
	for _, tc := range cfg.Terminals {
		if tc.Disabled {
			continue
		}
		h := healthByTID[tc.TerminalID()]
		if onlyOffline && h.Online {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Go(func() {
			defer func() { <-sem }()
			d.keepaliveOneTerminal(ctx, tc, h.Online, doICMP, doT8, timeout)
		})
	}
	wg.Wait()
}

func (d *Daemon) keepaliveOneTerminal(
	ctx context.Context,
	tc config.TerminalConfig,
	wasOnline, doICMP, doT8 bool,
	timeout time.Duration,
) {
	defer func() {
		if r := recover(); r != nil {
			d.logger.ErrorContext(ctx, "panic recovered in terminal keepalive probe", "terminal", tc.Name, "panic", r)
		}
	}()
	if doICMP {
		pCtx, cancel := context.WithTimeout(ctx, timeout)
		rtt, err := d.PingTerminalICMP(pCtx, tc.IP)
		cancel()
		if err != nil {
			d.logger.WarnContext(ctx, "keepalive ICMP ping failed", "terminal", tc.Name, "ip", tc.IP, "was_online", wasOnline, "err", err)
		} else if !wasOnline {
			d.logger.InfoContext(ctx, "keepalive ICMP ping succeeded for offline terminal", "terminal", tc.Name, "ip", tc.IP, "rtt_ms", rtt.Milliseconds())
		}
	}
	if doT8 {
		pCtx, cancel := context.WithTimeout(ctx, timeout)
		ack, err := d.ProbeTerminal(pCtx, tc.TerminalAddress())
		cancel()
		if err != nil {
			d.logger.WarnContext(ctx, "keepalive T8 probe failed", "terminal", tc.Name, "addr", tc.TerminalAddress(), "was_online", wasOnline, "err", err)
		} else if !wasOnline {
			d.logger.InfoContext(ctx, "keepalive T8 probe woke offline terminal", "terminal", tc.Name, "addr", tc.TerminalAddress(), "ack", fmt.Sprintf("0x%04x", ack))
		}
	}
}
