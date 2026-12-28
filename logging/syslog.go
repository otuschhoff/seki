package logging

import (
	"context"
	"errors"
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
	syslogDialTimeout       = 3 * time.Second
	syslogWriteTimeout      = 2 * time.Second
	syslogReconnectCooldown = 5 * time.Second

	defaultUnixSyslogAddr = "/dev/log"
	defaultNetSyslogAddr  = "127.0.0.1:514"
	defaultSyslogTag      = "sekid"
	defaultSyslogFacility = "daemon"

	syslogSeverityErr   = 3
	syslogSeverityWarn  = 4
	syslogSeverityInfo  = 6
	syslogSeverityDebug = 7
	syslogFacilityShift = 8

	// RFC 5424 §6.2.4 / §6.2.5 PRINTUSASCII bounds and header token limits.
	rfc5424MinPrintable = 33
	rfc5424MaxPrintable = 126
	rfc5424MaxHostname  = 255
	rfc5424MaxAppName   = 48

	// RFC 5424 numeric syslog facility codes.
	facilityKern   = 0
	facilityUser   = 1
	facilityDaemon = 3
	facilityAuth   = 4
	facilitySyslog = 5
	facilityLocal0 = 16
	facilityLocal1 = 17
	facilityLocal2 = 18
	facilityLocal3 = 19
	facilityLocal4 = 20
	facilityLocal5 = 21
	facilityLocal6 = 22
	facilityLocal7 = 23
)

func parseSyslogFacility(name string) (int, bool) {
	switch name {
	case "kern":
		return facilityKern, true
	case "user":
		return facilityUser, true
	case "daemon":
		return facilityDaemon, true
	case "auth":
		return facilityAuth, true
	case "syslog":
		return facilitySyslog, true
	case "local0":
		return facilityLocal0, true
	case "local1":
		return facilityLocal1, true
	case "local2":
		return facilityLocal2, true
	case "local3":
		return facilityLocal3, true
	case "local4":
		return facilityLocal4, true
	case "local5":
		return facilityLocal5, true
	case "local6":
		return facilityLocal6, true
	case "local7":
		return facilityLocal7, true
	default:
		return 0, false
	}
}

type syslogConnState struct {
	mu           sync.Mutex
	conn         net.Conn
	lastDialFail time.Time
}

// SyslogHandler is a cross-platform pure-Go RFC 5424 [slog.Handler] supporting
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

	state *syslogConnState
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
			addr = defaultUnixSyslogAddr
		} else {
			addr = defaultNetSyslogAddr
		}
	}
	tag := sanitizeSyslogToken(cfg.Tag, defaultSyslogTag, rfc5424MaxAppName)
	facName := strings.ToLower(strings.TrimSpace(cfg.Facility))
	if facName == "" {
		facName = defaultSyslogFacility
	}
	fac, ok := parseSyslogFacility(facName)
	if !ok {
		return nil, fmt.Errorf("unsupported syslog facility %q", cfg.Facility)
	}
	rawHost, _ := os.Hostname()
	host := sanitizeSyslogToken(rawHost, "-", rfc5424MaxHostname)

	h := &SyslogHandler{
		network:  network,
		address:  addr,
		tag:      tag,
		facility: fac,
		hostname: host,
		pid:      os.Getpid(),
		level:    level,
		state:    &syslogConnState{},
	}
	if err := h.dialLocked(context.Background()); err != nil {
		return nil, err
	}
	return h, nil
}

// sanitizeSyslogToken enforces RFC 5424 §6.2.4/§6.2.5 PRINTUSASCII (%d33-126)
// and maxLen constraints on HOSTNAME and APP-NAME so whitespace, CR/LF, or NUL
// characters can never inject forged syslog header fields or TCP frames.
func sanitizeSyslogToken(raw, fallback string, maxLen int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	var b strings.Builder
	b.Grow(min(len(trimmed), maxLen))
	for i := range len(trimmed) {
		ch := trimmed[i]
		if ch >= rfc5424MinPrintable && ch <= rfc5424MaxPrintable {
			b.WriteByte(ch)
			if b.Len() >= maxLen {
				break
			}
		}
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}

func (h *SyslogHandler) dialLocked(ctx context.Context) error {
	if !h.state.lastDialFail.IsZero() && time.Since(h.state.lastDialFail) < syslogReconnectCooldown {
		return fmt.Errorf("syslog %s://%s reconnect cooling down", h.network, h.address)
	}
	d := net.Dialer{Timeout: syslogDialTimeout}
	c, err := d.DialContext(ctx, h.network, h.address)
	if err != nil {
		// Do not penalize the shared syslog sink with a reconnect cooldown when
		// only an individual caller's context was canceled.
		if ctx == nil || ctx.Err() == nil {
			h.state.lastDialFail = time.Now()
		}
		return fmt.Errorf("dial syslog %s://%s: %w", h.network, h.address, err)
	}
	h.state.lastDialFail = time.Time{}
	h.state.conn = c
	return nil
}

// Close closes the underlying syslog socket.
func (h *SyslogHandler) Close() error {
	h.state.mu.Lock()
	defer h.state.mu.Unlock()
	if h.state.conn != nil {
		err := h.state.conn.Close()
		h.state.conn = nil
		return err
	}
	return nil
}

// Enabled reports whether records at lvl are forwarded to the syslog sink.
func (h *SyslogHandler) Enabled(_ context.Context, lvl slog.Level) bool {
	return lvl >= h.level
}

// Handle formats r as an RFC 5424 syslog message and writes it to the sink,
// transparently reconnecting once if the existing connection fails.
func (h *SyslogHandler) Handle(ctx context.Context, r slog.Record) error {
	sev := syslogSeverityInfo
	switch {
	case r.Level >= slog.LevelError:
		sev = syslogSeverityErr
	case r.Level >= slog.LevelWarn:
		sev = syslogSeverityWarn
	case r.Level <= slog.LevelDebug:
		sev = syslogSeverityDebug
	}
	pri := h.facility*syslogFacilityShift + sev
	ts := r.Time
	if ts.IsZero() {
		ts = time.Now()
	}

	var b strings.Builder
	// RFC 5424: <PRI>1 TIMESTAMP HOSTNAME APP-NAME PROCID MSGID - MSG
	fmt.Fprintf(&b, "<%d>1 %s %s %s %d - - ",
		pri,
		ts.UTC().Format(time.RFC3339),
		h.hostname,
		h.tag,
		h.pid,
	)
	writeSanitizedString(&b, r.Message)
	appendFormattedAttrs(&b, h.group, h.attrs, r, true)
	if h.network == "tcp" {
		b.WriteByte('\n')
	}
	payload := []byte(b.String())

	h.state.mu.Lock()
	defer h.state.mu.Unlock()
	if h.state.conn == nil {
		if err := h.dialLocked(ctx); err != nil {
			return err
		}
	}
	conn := h.state.conn
	if conn == nil {
		return errors.New("syslog connection unavailable")
	}
	_ = conn.SetWriteDeadline(time.Now().Add(syslogWriteTimeout))
	if _, err := conn.Write(payload); err != nil {
		_ = conn.Close()
		h.state.conn = nil
		if derr := h.dialLocked(ctx); derr != nil {
			return err
		}
		conn = h.state.conn
		if conn == nil {
			return err
		}
		_ = conn.SetWriteDeadline(time.Now().Add(syslogWriteTimeout))
		_, err = conn.Write(payload)
		return err
	}
	return nil
}

// WithAttrs returns a shallow clone of h with attrs appended to every emitted record.
func (h *SyslogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := *h
	cp.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &cp
}

// WithGroup returns a shallow clone of h that qualifies subsequent attributes with name.
func (h *SyslogHandler) WithGroup(name string) slog.Handler {
	cp := *h
	if cp.group == "" {
		cp.group = name
	} else {
		cp.group = cp.group + "." + name
	}
	return &cp
}
