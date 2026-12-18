// Package logging configures structured slog loggers for sekid and sekictl,
// supporting console/journald output, native OS logging (Windows Event Log),
// and a separate cross-platform RFC 5424 syslog sink (UDP, TCP, or Unix socket).
package logging

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/otuschhoff/seki/config"
)

// ParseLevel parses a textual log level into slog.Level.
func ParseLevel(levelStr string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(levelStr)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info", "":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("invalid log level %q (want debug, info, warn, error)", levelStr)
	}
}

// Setup builds a structured *slog.Logger writing to console (stderr if nil),
// optional OS native log (Windows Event Log on Windows; journald via stderr on Linux),
// and an optional separate syslog sink. The returned cleanup func flushes and closes
// all auxiliary sinks.
func Setup(cfg config.LoggingConfig, console io.Writer) (*slog.Logger, func() error, error) {
	lvl, err := ParseLevel(cfg.Level)
	if err != nil {
		return nil, nil, err
	}
	if console == nil {
		console = os.Stderr
	}

	hOpts := &slog.HandlerOptions{Level: lvl}
	var base slog.Handler
	switch strings.ToLower(strings.TrimSpace(cfg.Format)) {
	case "json", "":
		base = slog.NewJSONHandler(console, hOpts)
	case "text":
		base = slog.NewTextHandler(console, hOpts)
	default:
		return nil, nil, fmt.Errorf("invalid log format %q (want json, text)", cfg.Format)
	}

	handlers := []slog.Handler{base}
	var closers []func() error

	if cfg.OSLog {
		if h, closeFn, err := newOSLogHandler(lvl, "sekid"); err == nil && h != nil {
			handlers = append(handlers, h)
			if closeFn != nil {
				closers = append(closers, closeFn)
			}
		}
	}

	if cfg.Syslog.Enabled {
		sh, err := NewSyslogHandler(cfg.Syslog, lvl)
		if err != nil {
			closeAll(closers)
			return nil, nil, fmt.Errorf("init syslog handler: %w", err)
		}
		handlers = append(handlers, sh)
		closers = append(closers, sh.Close)
	}

	var rootHandler slog.Handler
	if len(handlers) == 1 {
		rootHandler = handlers[0]
	} else {
		rootHandler = &multiHandler{handlers: handlers}
	}

	cleanup := func() error {
		return closeAll(closers)
	}
	return slog.New(rootHandler), cleanup, nil
}

func closeAll(closers []func() error) error {
	var errs []error
	for _, fn := range closers {
		if err := fn(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

type multiHandler struct {
	handlers []slog.Handler
}

func (m *multiHandler) Enabled(ctx context.Context, lvl slog.Level) bool {
	for _, h := range m.handlers {
		if h.Enabled(ctx, lvl) {
			return true
		}
	}
	return false
}

func (m *multiHandler) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range m.handlers {
		if h.Enabled(ctx, r.Level) {
			if err := h.Handle(ctx, r.Clone()); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (m *multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		next[i] = h.WithAttrs(attrs)
	}
	return &multiHandler{handlers: next}
}

func (m *multiHandler) WithGroup(name string) slog.Handler {
	next := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		next[i] = h.WithGroup(name)
	}
	return &multiHandler{handlers: next}
}
