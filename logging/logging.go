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
	"strconv"
	"strings"
	"time"

	"github.com/otuschhoff/seki/config"
)

// ParseLevel parses a textual log level into [slog.Level].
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

// Setup builds a structured *[slog.Logger] writing to console (stderr if nil),
// optional OS native log (Windows Event Log on Windows; journald via stderr on Linux),
// an optional separate syslog sink, and any caller-supplied extraHandlers (e.g. control.EventHub).
// The returned cleanup func flushes and closes all auxiliary sinks.
func Setup(cfg config.LoggingConfig, console io.Writer, extraHandlers ...slog.Handler) (*slog.Logger, func() error, error) {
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

	handlers := make([]slog.Handler, 0, 2+len(extraHandlers))
	handlers = append(handlers, base)
	var closers []func() error

	if cfg.OSLog {
		h, closeFn, err := newOSLogHandler(lvl, "sekid")
		if err != nil {
			slog.New(base).Warn("OS native logging unavailable; falling back to console/syslog", "err", err)
		} else if h != nil {
			handlers = append(handlers, h)
			closers = appendIfNonNil(closers, closeFn)
		}
	}

	if cfg.Syslog.Enabled {
		sh, err := NewSyslogHandler(cfg.Syslog, lvl)
		if err != nil {
			_ = closeAll(closers)
			return nil, nil, fmt.Errorf("init syslog handler: %w", err)
		}
		handlers = append(handlers, sh)
		closers = append(closers, sh.Close)
	}

	for _, eh := range extraHandlers {
		if eh != nil {
			handlers = append(handlers, eh)
		}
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

// writeSanitizedString appends s to b, replacing CR, LF, and NUL control
// characters with spaces to prevent RFC 5424 / TCP syslog line-injection or
// C-string truncation attacks.
func writeSanitizedString(b *strings.Builder, s string) {
	if !strings.ContainsAny(s, "\r\n\x00") {
		b.WriteString(s)
		return
	}
	for i := range len(s) {
		if s[i] == '\r' || s[i] == '\n' || s[i] == '\x00' {
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(s[i])
	}
}

func appendIfNonNil(closers []func() error, fn func() error) []func() error {
	if fn != nil {
		return append(closers, fn)
	}
	return closers
}

func joinAttrPrefix(prefix, key string) string {
	if key == "" {
		return prefix
	}
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

// appendScopedAttrs copies existing and appends attrs qualified with the group
// active at WithAttrs call time, matching [log/slog.Handler] scoping semantics
// so subsequent WithGroup calls never retroactively prefix earlier attributes.
func appendScopedAttrs(existing []slog.Attr, group string, attrs []slog.Attr) []slog.Attr {
	out := make([]slog.Attr, len(existing), len(existing)+len(attrs))
	copy(out, existing)
	for _, a := range attrs {
		if group != "" && a.Key != "" {
			a.Key = joinAttrPrefix(group, a.Key)
		}
		out = append(out, a)
	}
	return out
}

// appendFormattedAttrs formats baseAttrs and record attributes into b using
// type-aware formatting (avoiding [fmt.Sprint] heap allocations for common types).
// Pre-attached baseAttrs must already carry any group prefix active when
// WithAttrs was called (via [appendScopedAttrs]).
func appendFormattedAttrs(b *strings.Builder, group string, baseAttrs []slog.Attr, r slog.Record, sanitizeNewlines bool) {
	var numBuf [64]byte
	writeStr := func(s string) {
		if sanitizeNewlines {
			writeSanitizedString(b, s)
			return
		}
		b.WriteString(s)
	}
	var writeAttr func(prefix string, a slog.Attr)
	writeAttr = func(prefix string, a slog.Attr) {
		if a.Equal(slog.Attr{}) {
			return
		}
		v := a.Value.Resolve()
		if v.Kind() == slog.KindGroup {
			nextPrefix := joinAttrPrefix(prefix, a.Key)
			for _, ga := range v.Group() {
				writeAttr(nextPrefix, ga)
			}
			return
		}
		b.WriteByte(' ')
		if prefix != "" {
			writeStr(prefix)
			b.WriteByte('.')
		}
		writeStr(a.Key)
		b.WriteByte('=')
		appendAttrValue(b, v, &numBuf, writeStr)
	}
	for _, a := range baseAttrs {
		writeAttr("", a)
	}
	r.Attrs(func(a slog.Attr) bool {
		writeAttr(group, a)
		return true
	})
}

func appendAttrValue(b *strings.Builder, v slog.Value, numBuf *[64]byte, writeStr func(string)) {
	switch v.Kind() {
	case slog.KindString:
		writeStr(v.String())
	case slog.KindInt64:
		b.Write(strconv.AppendInt(numBuf[:0], v.Int64(), 10))
	case slog.KindUint64:
		b.Write(strconv.AppendUint(numBuf[:0], v.Uint64(), 10))
	case slog.KindBool:
		b.Write(strconv.AppendBool(numBuf[:0], v.Bool()))
	case slog.KindFloat64:
		b.Write(strconv.AppendFloat(numBuf[:0], v.Float64(), 'g', -1, 64))
	case slog.KindDuration:
		b.WriteString(v.Duration().String())
	case slog.KindTime:
		b.Write(v.Time().UTC().AppendFormat(numBuf[:0], time.RFC3339))
	case slog.KindAny, slog.KindGroup, slog.KindLogValuer:
		writeStr(fmt.Sprint(v.Any()))
	default:
		writeStr(fmt.Sprint(v.Any()))
	}
}
