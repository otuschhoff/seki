package TimeAccess

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/orders"
)

// InMemoryTransport embeds *seki.Daemon in the same Go process with zero
// TCP :3001/:3005 traffic and zero disk staging files.
type InMemoryTransport struct {
	cfg         Config
	logger      *slog.Logger
	daemonOpts  []seki.Option
	daemon      *seki.Daemon
	pollTimeout time.Duration

	mu      sync.Mutex
	started bool
}

// NewInMemoryTransport constructs an in-process Transport backed by seki.Daemon.
func NewInMemoryTransport(cfg Config, logger *slog.Logger, opts ...seki.Option) *InMemoryTransport {
	if logger == nil {
		logger = slog.Default()
	}
	return &InMemoryTransport{
		cfg:         cfg,
		logger:      logger.With("transport", "inmem"),
		daemonOpts:  opts,
		pollTimeout: cfg.OrderPollTimeout.Std(),
	}
}

// Daemon returns the underlying embedded *seki.Daemon (nil before Start).
func (t *InMemoryTransport) Daemon() *seki.Daemon {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.daemon
}

// Start creates and starts the embedded seki.Daemon, registering onBooking as a
// pre-ACK BookingSink.
func (t *InMemoryTransport) Start(ctx context.Context, onBooking BookingHandler) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.started {
		return nil
	}
	if t.cfg.Seki == nil {
		return errors.New("inmem transport requires non-nil Seki config")
	}
	opts := make([]seki.Option, 0, len(t.daemonOpts)+2)
	opts = append(opts, seki.WithLogger(t.logger))
	if onBooking != nil {
		opts = append(opts, seki.WithBookingSink(func(cbCtx context.Context, ev TermProto.BookingEvent) error {
			return onBooking(cbCtx, ev.Record)
		}))
	}
	opts = append(opts, t.daemonOpts...)

	d, err := seki.New(*t.cfg.Seki, opts...)
	if err != nil {
		return fmt.Errorf("create embedded seki daemon: %w", err)
	}
	if err := d.Start(ctx); err != nil {
		return fmt.Errorf("start embedded seki daemon: %w", err)
	}
	t.daemon = d
	t.started = true
	return nil
}

// Stop gracefully shuts down the embedded seki.Daemon.
func (t *InMemoryTransport) Stop(ctx context.Context) error {
	t.mu.Lock()
	d := t.daemon
	t.started = false
	t.mu.Unlock()
	if d == nil {
		return nil
	}
	return d.Stop(ctx)
}

// ExecuteOrder submits p directly to the embedded seki.Daemon and polls until
// the order reaches FinishedOK or FinishedError.
func (t *InMemoryTransport) ExecuteOrder(ctx context.Context, p OrderPayload) (string, error) {
	d := t.Daemon()
	if d == nil {
		return "", errors.New("inmem transport not started")
	}
	ord, err := d.SubmitOrder(ctx, orders.OrderRequest{
		OrderType:  p.OrderType,
		Subcommand: p.Subcommand,
		File:       p.FileName,
		Data:       p.Data,
		GID:        p.GID,
		DID:        p.DID,
	})
	if err != nil {
		return "", fmt.Errorf("submit in-memory order %s: %w", p.OrderType, err)
	}

	deadline := time.NewTimer(t.pollTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		cur, ok := d.ReadOrderStatus(ord.ID)
		if ok {
			switch cur.State {
			case orders.StateFinishedOK:
				return string(cur.State), nil
			case orders.StateFinishedError:
				return string(cur.State), fmt.Errorf("order %s failed: %s", ord.ID, cur.ErrorMessage)
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline.C:
			return "", fmt.Errorf("order %s (%s) timed out after %s", ord.ID, p.OrderType, t.pollTimeout)
		case <-ticker.C:
		}
	}
}
