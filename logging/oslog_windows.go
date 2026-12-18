//go:build windows

package logging

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"golang.org/x/sys/windows/svc/eventlog"
)

const (
	winEventIDInfo  = 1000
	winEventIDWarn  = 2000
	winEventIDError = 3000
)

type winEventLogHandler struct {
	el    *eventlog.Log
	level slog.Level
	attrs []slog.Attr
	group string
}

func newOSLogHandler(level slog.Level, source string) (slog.Handler, func() error, error) {
	if source == "" {
		source = "sekid"
	}
	el, err := eventlog.Open(source)
	if err != nil {
		// Fall back gracefully when running outside an installed Windows Service source.
		return nil, nil, err
	}
	return &winEventLogHandler{el: el, level: level}, el.Close, nil
}

func (h *winEventLogHandler) Enabled(_ context.Context, lvl slog.Level) bool {
	return lvl >= h.level
}

func (h *winEventLogHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Message)
	writeAttr := func(a slog.Attr) {
		if a.Equal(slog.Attr{}) {
			return
		}
		b.WriteByte(' ')
		if h.group != "" {
			b.WriteString(h.group)
			b.WriteByte('.')
		}
		b.WriteString(a.Key)
		b.WriteByte('=')
		b.WriteString(fmt.Sprint(a.Value.Any()))
	}
	for _, a := range h.attrs {
		writeAttr(a)
	}
	r.Attrs(func(a slog.Attr) bool {
		writeAttr(a)
		return true
	})

	msg := b.String()
	switch {
	case r.Level >= slog.LevelError:
		return h.el.Error(winEventIDError, msg)
	case r.Level >= slog.LevelWarn:
		return h.el.Warning(winEventIDWarn, msg)
	default:
		return h.el.Info(winEventIDInfo, msg)
	}
}

func (h *winEventLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := *h
	cp.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &cp
}

func (h *winEventLogHandler) WithGroup(name string) slog.Handler {
	cp := *h
	if cp.group == "" {
		cp.group = name
	} else {
		cp.group = cp.group + "." + name
	}
	return &cp
}
