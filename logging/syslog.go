package logging

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/seki/config"
)

const (
	syslogDialTimeout  = 3 * time.Second
	syslogWriteTimeout = 2 * time.Second

	syslogSeverityErr   = 3
	syslogSeverityWarn  = 4
	syslogSeverityInfo  = 6
	syslogSeverityDebug = 7
)

var syslogFacilities = map[string]int{
	"kern":   0,
	"user":   1,
	"daemon": 3,
	"auth":   4,
	"syslog": 5,
	"local0": 16,
	"local1": 17,
	"local2": 18,
	"local3": 19,
	"local4": 20,
	"local5": 21,
	"local6": 22,
	"local7": 23,
}

// SyslogHandler is a cross-platform pure-Go RFC 5424 slog.Handler supporting
// UDP, TCP, and Unix domain socket syslog destinations.
type SyslogHandler struct {
	network  string
	address  string
	tag      string
	facility int
	hostname string
	pid      int
	level    slog.Level

	attrs []slog.Attr
	group string

	mu   *sync.Mutex
	conn *net.Conn
}

// NewSyslogHandler creates and dials a separate syslog sink.
func NewSyslogHandler(cfg config.SyslogConfig, level slog.Level) (*SyslogHandler, error) {
	network := strings.ToLower(strings.TrimSpace(cfg.Network))
	if network == "" {
		network = "udp"
	}
	switch network {
	case "udp", "tcp", "unix", "unixgram":
	default:
		return nil, fmt.Errorf("unsupported syslog network %q (want udp, tcp, unix, unixgram)", cfg.Network)
	}
	addr := strings.TrimSpace(cfg.Address)
	if addr == "" {
		if network == "unix" || network == "unixgram" {
			addr = "/dev/log"
		} else {
			addr = "127.0.0.1:514"
		}
	}
	tag := strings.TrimSpace(cfg.Tag)
	if tag == "" {
		tag = "sekid"
	}
	facName := strings.ToLower(strings.TrimSpace(cfg.Facility))
	if facName == "" {
		facName = "daemon"
	}
	fac, ok := syslogFacilities[facName]
	if !ok {
		return nil, fmt.Errorf("unsupported syslog facility %q", cfg.Facility)
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "-"
	}

	var connPtr net.Conn
	h := &SyslogHandler{
		network:  network,
		address:  addr,
		tag:      tag,
		facility: fac,
		hostname: host,
		pid:      os.Getpid(),
		level:    level,
		mu:       &sync.Mutex{},
		conn:     &connPtr,
	}
	if err := h.dialLocked(); err != nil {
		return nil, err
	}
	return h, nil
}

func (h *SyslogHandler) dialLocked() error {
	c, err := net.DialTimeout(h.network, h.address, syslogDialTimeout)
	if err != nil {
		return fmt.Errorf("dial syslog %s://%s: %w", h.network, h.address, err)
	}
	*h.conn = c
	return nil
}

// Close closes the underlying syslog socket.
func (h *SyslogHandler) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if *h.conn != nil {
		err := (*h.conn).Close()
		*h.conn = nil
		return err
	}
	return nil
}

func (h *SyslogHandler) Enabled(_ context.Context, lvl slog.Level) bool {
	return lvl >= h.level
}

func (h *SyslogHandler) Handle(_ context.Context, r slog.Record) error {
	sev := syslogSeverityInfo
	switch {
	case r.Level >= slog.LevelError:
		sev = syslogSeverityErr
	case r.Level >= slog.LevelWarn:
		sev = syslogSeverityWarn
	case r.Level <= slog.LevelDebug:
		sev = syslogSeverityDebug
	}
	pri := h.facility*8 + sev
	ts := r.Time
	if ts.IsZero() {
		ts = time.Now()
	}

	var b strings.Builder
	// RFC 5424: <PRI>1 TIMESTAMP HOSTNAME APP-NAME PROCID MSGID - MSG
	fmt.Fprintf(&b, "<%d>1 %s %s %s %d - - %s",
		pri,
		ts.UTC().Format(time.RFC3339),
		h.hostname,
		h.tag,
		h.pid,
		r.Message,
	)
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
	if h.network == "tcp" {
		b.WriteByte('\n')
	}
	payload := []byte(b.String())

	h.mu.Lock()
	defer h.mu.Unlock()
	if *h.conn == nil {
		if err := h.dialLocked(); err != nil {
			return err
		}
	}
	_ = (*h.conn).SetWriteDeadline(time.Now().Add(syslogWriteTimeout))
	if _, err := (*h.conn).Write(payload); err != nil {
		_ = (*h.conn).Close()
		*h.conn = nil
		if derr := h.dialLocked(); derr != nil {
			return err
		}
		_ = (*h.conn).SetWriteDeadline(time.Now().Add(syslogWriteTimeout))
		_, err = (*h.conn).Write(payload)
		return err
	}
	return nil
}

func (h *SyslogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := *h
	cp.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &cp
}

func (h *SyslogHandler) WithGroup(name string) slog.Handler {
	cp := *h
	if cp.group == "" {
		cp.group = name
	} else {
		cp.group = cp.group + "." + name
	}
	return &cp
}
