// Package influx implements an optional, zero-external-dependency InfluxDB v2
// Line Protocol HTTP metrics sender (/api/v2/write) for seki.
package influx

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/config"
)

const (
	// EnvToken is the environment variable fallback for InfluxDB v2 API tokens
	// so secrets do not need to be stored in seki.json.
	EnvToken = "SEKI_INFLUX_TOKEN"

	defaultInterval          = 30 * time.Second
	defaultTimeout           = 10 * time.Second
	defaultMeasurementPrefix = "seki"
	maxErrBodyBytes          = 512
	initPayloadBufBytes      = 1024
)

// HealthSource supplies per-terminal runtime health snapshots.
type HealthSource interface {
	StreamHealth() []TermProto.TerminalHealth
}

// OrderMetrics supplies order queue counters.
type OrderMetrics interface {
	Metrics() (total, failed uint64)
}

// PushMetrics supplies live booking push counters.
type PushMetrics interface {
	Metrics() (spooled, pushed, filtered, pushErrors uint64)
}

// Sender periodically formats seki terminal and daemon metrics as InfluxDB v2
// Line Protocol and POSTs them to <URL>/api/v2/write?org=...&bucket=...&precision=ns.
type Sender struct {
	clientName string
	streamName string
	prefix     string
	writeURL   string
	token      string
	interval   time.Duration

	health HealthSource
	orders OrderMetrics
	push   PushMetrics
	logger *slog.Logger
	http   *http.Client

	mu      sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	writesOK   atomic.Uint64
	writesFail atomic.Uint64
}

// ResolveToken returns the trimmed InfluxDB v2 token from cfg.Token or the
// SEKI_INFLUX_TOKEN environment variable (trimmed to prevent newline header errors).
func ResolveToken(cfg config.InfluxDBConfig) string {
	if tok := strings.TrimSpace(cfg.Token); tok != "" {
		return tok
	}
	return strings.TrimSpace(os.Getenv(EnvToken))
}

// NewSender validates cfg and constructs an InfluxDB v2 metrics sender.
func NewSender(
	cfg config.InfluxDBConfig,
	clientName, streamName string,
	health HealthSource,
	ord OrderMetrics,
	push PushMetrics,
	logger *slog.Logger,
) (*Sender, error) {
	if logger == nil {
		logger = slog.Default()
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	if baseURL == "" {
		return nil, errors.New("influx: url is required when influxdb is enabled")
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("influx: invalid url %q (want http:// or https://)", cfg.URL)
	}
	org := strings.TrimSpace(cfg.Org)
	bucket := strings.TrimSpace(cfg.Bucket)
	if org == "" || bucket == "" {
		return nil, errors.New("influx: org and bucket are required when influxdb is enabled")
	}
	token := ResolveToken(cfg)
	if token == "" {
		return nil, fmt.Errorf("influx: api token is required (set influxdb.token or %s)", EnvToken)
	}

	interval := cfg.Interval.Std()
	if interval <= 0 {
		interval = defaultInterval
	}
	timeout := cfg.Timeout.Std()
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	prefix := strings.TrimSpace(cfg.MeasurementPrefix)
	if prefix == "" {
		prefix = defaultMeasurementPrefix
	}

	q := url.Values{}
	q.Set("org", org)
	q.Set("bucket", bucket)
	q.Set("precision", "ns")
	writeURL := baseURL + "/api/v2/write?" + q.Encode()

	compLogger := logger.With("component", "influxdb")
	var tr *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		tr = dt.Clone()
	} else {
		tr = &http.Transport{}
	}
	if cfg.InsecureSkipVerify {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		tr.TLSClientConfig.InsecureSkipVerify = true
		compLogger.Warn("influxdb TLS certificate verification disabled (insecure_skip_verify=true)")
	}

	return &Sender{
		clientName: clientName,
		streamName: streamName,
		prefix:     prefix,
		writeURL:   writeURL,
		token:      token,
		interval:   interval,
		health:     health,
		orders:     ord,
		push:       push,
		logger:     compLogger,
		http: &http.Client{
			Transport: tr,
			Timeout:   timeout,
		},
	}, nil
}

// Start launches the periodic InfluxDB v2 push goroutine.
func (s *Sender) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started || s.stopped {
		s.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.started = true
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		s.loop(runCtx)
	}()
	s.logger.Info("influxdb v2 sender started", "interval", s.interval.String())
}

// Stop stops the periodic sender and waits for any in-flight HTTP write to finish.
// Calling Stop multiple times is safe and idempotent.
func (s *Sender) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
	s.http.CloseIdleConnections()
}

// Metrics returns successful and failed InfluxDB write counts.
func (s *Sender) Metrics() (okTotal, failTotal uint64) {
	return s.writesOK.Load(), s.writesFail.Load()
}

func (s *Sender) loop(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.safeSend(ctx)
		}
	}
}

func (s *Sender) safeSend(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("panic recovered in influxdb sender", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	if err := s.SendOnce(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
		s.writesFail.Add(1)
		s.logger.Warn("influxdb v2 write failed", "err", err)
		return
	}
	if ctx.Err() == nil {
		s.writesOK.Add(1)
	}
}

// SendOnce builds one Line Protocol batch for timestamp ts and POSTs it to InfluxDB v2.
func (s *Sender) SendOnce(ctx context.Context, ts time.Time) error {
	payload := s.FormatLineProtocol(ts)
	if len(payload) == 0 {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.writeURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build influx write request: %w", err)
	}
	req.Header.Set("Authorization", "Token "+s.token)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")

	res, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("post influx write: %w", err)
	}
	defer res.Body.Close()

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, maxErrBodyBytes))
		return fmt.Errorf("influx write HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxErrBodyBytes))
	return nil
}

// FormatLineProtocol encodes current terminal and daemon metrics into InfluxDB v2 Line Protocol.
func (s *Sender) FormatLineProtocol(ts time.Time) []byte {
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	ns := ts.UnixNano()

	var b bytes.Buffer
	b.Grow(initPayloadBufBytes)

	clientTag := escapeTagValue(s.clientName)
	streamTag := escapeTagValue(s.streamName)
	measPrefix := escapeMeasurement(s.prefix)

	if s.health != nil {
		for _, h := range s.health.StreamHealth() {
			online := 0
			if h.Online {
				online = 1
			}
			configured := 0
			if h.Configured {
				configured = 1
			}
			fmt.Fprintf(&b, "%s_terminal,client=%s,stream=%s,terminal=%s,tid=%s,ip=%s online=%di,configured=%di,packets_in=%du,packets_out=%du,retransmits=%du,bookings_total=%du %d\n",
				measPrefix,
				clientTag,
				streamTag,
				escapeTagValue(h.Name),
				escapeTagValue(h.TerminalID),
				escapeTagValue(h.IP),
				online,
				configured,
				h.PacketsIn,
				h.PacketsOut,
				h.Retransmits,
				h.BookingsTotal,
				ns,
			)
		}
	}

	ds, hasDrops := s.health.(interface{ DroppedPackets() uint64 })
	if hasDrops || s.orders != nil || s.push != nil {
		fmt.Fprintf(&b, "%s_daemon,client=%s,stream=%s ", measPrefix, clientTag, streamTag)
		first := true
		sep := func() {
			if !first {
				b.WriteByte(',')
			}
			first = false
		}
		if hasDrops {
			sep()
			fmt.Fprintf(&b, "udp_dropped_packets=%du", ds.DroppedPackets())
		}
		if s.orders != nil {
			tot, failed := s.orders.Metrics()
			sep()
			fmt.Fprintf(&b, "orders_total=%du,orders_failed=%du", tot, failed)
		}
		if s.push != nil {
			spooled, pushed, filtered, errs := s.push.Metrics()
			sep()
			fmt.Fprintf(&b, "bookings_spooled=%du,bookings_pushed=%du,bookings_filtered=%du,bookings_push_errors=%du",
				spooled, pushed, filtered, errs)
		}
		fmt.Fprintf(&b, " %d\n", ns)
	}
	return b.Bytes()
}

var (
	tagValEscaper = strings.NewReplacer(",", `\,`, "=", `\=`, " ", `\ `, "\r", "", "\n", "")
	measEscaper   = strings.NewReplacer(",", `\,`, " ", `\ `, "\r", "", "\n", "")
)

func escapeTagValue(s string) string {
	if s == "" {
		return "unknown"
	}
	return tagValEscaper.Replace(s)
}

func escapeMeasurement(s string) string {
	if s == "" {
		return defaultMeasurementPrefix
	}
	return measEscaper.Replace(s)
}
