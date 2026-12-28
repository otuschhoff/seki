// Package influx implements an optional, zero-external-dependency InfluxDB v2
// Line Protocol HTTP metrics sender (/api/v2/write) for seki.
package influx

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/termproto"
)

const (
	// EnvToken is the environment variable fallback for InfluxDB v2 API tokens
	// so secrets do not need to be stored in seki.json.
	//nolint:gosec // G101: environment variable name, not a hardcoded credential
	EnvToken = "SEKI_INFLUX_TOKEN"

	defaultInterval          = 30 * time.Second
	defaultTimeout           = 10 * time.Second
	defaultMeasurementPrefix = "seki"
	defaultTagValue          = "unknown"
	maxErrBodyBytes          = 512
	initPayloadBufBytes      = 1024
	maxPooledBufCap          = 64 << 10
)

// HealthSource supplies per-terminal runtime health snapshots.
type HealthSource interface {
	StreamHealth() []termproto.TerminalHealth
}

// OrderMetrics supplies order queue counters.
type OrderMetrics interface {
	Metrics() (total, failed uint64)
}

// PushMetrics supplies live booking push counters.
type PushMetrics interface {
	Metrics() (spooled, pushed, filtered, pushErrors uint64)
}

// BufferMetricsSource optionally supplies TimeAccess catch-up buffer backlog and
// replay counters for export on the daemon measurement.
type BufferMetricsSource interface {
	BufferMetrics() (pending int64, replayed uint64)
}

// Sender periodically formats seki terminal and daemon metrics as InfluxDB v2
// Line Protocol and POSTs them to <URL>/api/v2/write?org=...&bucket=...&precision=ns.
type Sender struct {
	clientTag  string
	streamTag  string
	measPrefix string
	writeURL   string
	token      string
	interval   time.Duration

	health      HealthSource
	orders      OrderMetrics
	push        PushMetrics
	bufMetrics  atomic.Pointer[BufferMetricsSource]
	logger      *slog.Logger
	http        *http.Client
	payloadPool sync.Pool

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

type influxConnParams struct {
	baseURL string
	org     string
	bucket  string
	token   string
	client  *http.Client
}

func buildInfluxClient(cfg config.InfluxDBConfig, logger *slog.Logger) (influxConnParams, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	if baseURL == "" {
		return influxConnParams{}, errors.New("influx: url is required")
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return influxConnParams{}, fmt.Errorf("influx: invalid url %q (want http:// or https://)", cfg.URL)
	}
	org := strings.TrimSpace(cfg.Org)
	bucket := strings.TrimSpace(cfg.Bucket)
	if org == "" || bucket == "" {
		return influxConnParams{}, errors.New("influx: org and bucket are required")
	}
	token := ResolveToken(cfg)
	if token == "" {
		return influxConnParams{}, fmt.Errorf("influx: api token is required (set influxdb.token or %s)", EnvToken)
	}
	if strings.ContainsAny(token, "\r\n\x00") {
		return influxConnParams{}, errors.New("influx: api token must not contain control characters")
	}

	timeout := cfg.Timeout.Std()
	if timeout <= 0 {
		timeout = defaultTimeout
	}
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
		//nolint:gosec // G402: explicit operator opt-in for internal self-signed InfluxDB TLS, logged at startup
		tr.TLSClientConfig.InsecureSkipVerify = true
		if logger != nil {
			logger.Warn("influxdb TLS certificate verification disabled (insecure_skip_verify=true)")
		}
	}
	return influxConnParams{
		baseURL: baseURL,
		org:     org,
		bucket:  bucket,
		token:   token,
		client:  &http.Client{Transport: tr, Timeout: timeout},
	}, nil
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
	compLogger := logger.With("component", "influxdb")
	params, err := buildInfluxClient(cfg, compLogger)
	if err != nil {
		return nil, err
	}

	interval := cfg.Interval.Std()
	if interval <= 0 {
		interval = defaultInterval
	}
	prefix := strings.TrimSpace(cfg.MeasurementPrefix)
	if prefix == "" {
		prefix = defaultMeasurementPrefix
	}

	measPrefix := escapeMeasurement(prefix)
	if measPrefix == "" {
		measPrefix = defaultMeasurementPrefix
	}

	q := url.Values{}
	q.Set("org", params.org)
	q.Set("bucket", params.bucket)
	q.Set("precision", "ns")
	writeURL := params.baseURL + "/api/v2/write?" + q.Encode()

	return &Sender{
		clientTag:  escapeTagValue(clientName),
		streamTag:  escapeTagValue(streamName),
		measPrefix: measPrefix,
		writeURL:   writeURL,
		token:      params.token,
		interval:   interval,
		health:     health,
		orders:     ord,
		push:       push,
		logger:     compLogger,
		http:       params.client,
		payloadPool: sync.Pool{
			New: func() any {
				b := make([]byte, 0, initPayloadBufBytes)
				return &b
			},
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
	s.logger.InfoContext(ctx, "influxdb v2 sender started", "interval", s.interval.String())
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

// SetBufferMetrics attaches an optional TimeAccess catch-up buffer metrics source
// so buffer_pending_bookings and buffer_replayed_total are exported alongside
// daemon metrics. Passing nil disables buffer metric export.
func (s *Sender) SetBufferMetrics(src BufferMetricsSource) {
	if src == nil {
		s.bufMetrics.Store(nil)
		return
	}
	s.bufMetrics.Store(&src)
}

// Metrics returns successful and failed InfluxDB write counts.
func (s *Sender) Metrics() (uint64, uint64) {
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
			s.logger.ErrorContext(ctx, "panic recovered in influxdb sender", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	if err := s.SendOnce(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
		s.writesFail.Add(1)
		s.logger.WarnContext(ctx, "influxdb v2 write failed", "err", err)
		return
	}
	if ctx.Err() == nil {
		s.writesOK.Add(1)
	}
}

// SendOnce builds one Line Protocol batch for timestamp ts and POSTs it to InfluxDB v2.
func (s *Sender) SendOnce(ctx context.Context, ts time.Time) error {
	bp, ok := s.payloadPool.Get().(*[]byte)
	if !ok {
		b := make([]byte, 0, initPayloadBufBytes)
		bp = &b
	}
	buf := s.appendLineProtocol((*bp)[:0], ts)
	defer func() {
		if cap(buf) <= maxPooledBufCap {
			*bp = buf[:0]
			s.payloadPool.Put(bp)
		}
	}()
	if len(buf) == 0 {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.writeURL, bytes.NewReader(buf))
	if err != nil {
		return fmt.Errorf("build influx write request: %w", err)
	}
	req.Header.Set("Authorization", "Token "+s.token)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")

	res, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("post influx write: %w", err)
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, maxErrBodyBytes))
		return fmt.Errorf("influx write HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxErrBodyBytes))
	return nil
}

// FormatLineProtocol encodes current terminal and daemon metrics into InfluxDB v2 Line Protocol.
func (s *Sender) FormatLineProtocol(ts time.Time) []byte {
	return s.appendLineProtocol(make([]byte, 0, initPayloadBufBytes), ts)
}

func (s *Sender) appendLineProtocol(b []byte, ts time.Time) []byte {
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	ns := ts.UnixNano()
	if s.health != nil {
		b = s.appendTerminalMetrics(b, s.health.StreamHealth(), ts, ns)
	}
	return s.appendDaemonMetrics(b, ns)
}

func (s *Sender) appendTerminalMetrics(b []byte, health []termproto.TerminalHealth, ts time.Time, ns int64) []byte {
	for _, h := range health {
		online := int64(0)
		if h.Online {
			online = 1
		}
		configured := int64(0)
		if h.Configured {
			configured = 1
		}
		b = append(b, s.measPrefix...)
		b = append(b, "_terminal,client="...)
		b = append(b, s.clientTag...)
		b = append(b, ",stream="...)
		b = append(b, s.streamTag...)
		b = append(b, ",terminal="...)
		b = appendEscapedInflux(b, h.Name, true, true)
		b = append(b, ",tid="...)
		b = appendEscapedInflux(b, h.TerminalID, true, true)
		b = append(b, ",ip="...)
		b = appendEscapedInflux(b, h.IP, true, true)
		b = append(b, " online="...)
		b = strconv.AppendInt(b, online, 10)
		b = append(b, "i,configured="...)
		b = strconv.AppendInt(b, configured, 10)
		b = append(b, "i,packets_in="...)
		b = strconv.AppendUint(b, h.PacketsIn, 10)
		b = append(b, "u,packets_out="...)
		b = strconv.AppendUint(b, h.PacketsOut, 10)
		b = append(b, "u,retransmits="...)
		b = strconv.AppendUint(b, h.Retransmits, 10)
		b = append(b, "u,bookings_total="...)
		b = strconv.AppendUint(b, h.BookingsTotal, 10)
		b = append(b, "u,nacks="...)
		b = strconv.AppendUint(b, h.Nacks, 10)
		b = append(b, "u,config_requests="...)
		b = strconv.AppendUint(b, h.ConfigRequests, 10)
		b = append(b, "u,consecutive_timeouts="...)
		b = strconv.AppendUint(b, h.ConsecutiveTimeouts, 10)
		b = append(b, "u,last_ack_rtt_ms="...)
		b = strconv.AppendInt(b, h.LastAckRTTMs, 10)
		b = append(b, 'i')
		if !h.LastSeen.IsZero() {
			ageSec := max(int64(ts.Sub(h.LastSeen).Seconds()), 0)
			b = append(b, ",last_seen_age_s="...)
			b = strconv.AppendInt(b, ageSec, 10)
			b = append(b, 'i')
		}
		b = append(b, ' ')
		b = strconv.AppendInt(b, ns, 10)
		b = append(b, '\n')
	}
	return b
}

func (s *Sender) appendDaemonMetrics(b []byte, ns int64) []byte {
	ds, hasDrops := s.health.(interface{ DroppedPackets() uint64 })
	bufPtr := s.bufMetrics.Load()
	if !hasDrops && s.orders == nil && s.push == nil && bufPtr == nil {
		return b
	}
	b = append(b, s.measPrefix...)
	b = append(b, "_daemon,client="...)
	b = append(b, s.clientTag...)
	b = append(b, ",stream="...)
	b = append(b, s.streamTag...)
	b = append(b, ' ')
	sep := ""
	if hasDrops {
		b = append(b, "udp_dropped_packets="...)
		b = strconv.AppendUint(b, ds.DroppedPackets(), 10)
		b = append(b, 'u')
		sep = ","
	}
	if s.orders != nil {
		tot, failed := s.orders.Metrics()
		b = append(b, sep...)
		b = append(b, "orders_total="...)
		b = strconv.AppendUint(b, tot, 10)
		b = append(b, "u,orders_failed="...)
		b = strconv.AppendUint(b, failed, 10)
		b = append(b, 'u')
		sep = ","
	}
	if s.push != nil {
		spooled, pushed, filtered, errs := s.push.Metrics()
		b = append(b, sep...)
		b = append(b, "bookings_spooled="...)
		b = strconv.AppendUint(b, spooled, 10)
		b = append(b, "u,bookings_pushed="...)
		b = strconv.AppendUint(b, pushed, 10)
		b = append(b, "u,bookings_filtered="...)
		b = strconv.AppendUint(b, filtered, 10)
		b = append(b, "u,bookings_push_errors="...)
		b = strconv.AppendUint(b, errs, 10)
		b = append(b, 'u')
		sep = ","
	}
	if bufPtr != nil {
		pending, replayed := (*bufPtr).BufferMetrics()
		b = append(b, sep...)
		b = append(b, "buffer_pending_bookings="...)
		b = strconv.AppendInt(b, pending, 10)
		b = append(b, "i,buffer_replayed_total="...)
		b = strconv.AppendUint(b, replayed, 10)
		b = append(b, 'u')
	}
	b = append(b, ' ')
	b = strconv.AppendInt(b, ns, 10)
	b = append(b, '\n')
	return b
}

// appendEscapedInflux appends s to dst escaped for InfluxDB v2 Line Protocol
// without intermediate string allocations. Backslashes are escaped first so a
// trailing '\' cannot escape a subsequent delimiter; CR/LF are stripped.
// When fallbackEmpty is true, inputs that become empty after stripping CR/LF
// fall back to defaultTagValue ("unknown") so Line Protocol never emits an
// invalid empty tag value (e.g. "client=,").
func appendEscapedInflux(dst []byte, s string, escapeEquals, fallbackEmpty bool) []byte {
	start := len(dst)
	for i := range len(s) {
		switch c := s[i]; c {
		case '\\', ',', ' ':
			dst = append(dst, '\\', c)
		case '=':
			if escapeEquals {
				dst = append(dst, '\\', c)
			} else {
				dst = append(dst, c)
			}
		case '\r', '\n':
			// Strip newlines to preserve single-line Line Protocol framing.
		default:
			dst = append(dst, c)
		}
	}
	if len(dst) == start && fallbackEmpty {
		return append(dst, defaultTagValue...)
	}
	return dst
}

func escapeTagValue(s string) string {
	return string(appendEscapedInflux(make([]byte, 0, len(s)), s, true, true))
}

func escapeMeasurement(s string) string {
	return string(appendEscapedInflux(make([]byte, 0, len(s)), s, false, false))
}

// HealthCheckResult reports the outcome of a live InfluxDB v2 connectivity and auth probe.
type HealthCheckResult struct {
	URL       string  `json:"url"`
	Org       string  `json:"org"`
	Bucket    string  `json:"bucket"`
	Healthy   bool    `json:"healthy"`
	AuthOK    bool    `json:"auth_ok"`
	LatencyMS float64 `json:"latency_ms"`
	Error     string  `json:"error,omitempty"`
}

// CheckHealth validates cfg (including SEKI_INFLUX_TOKEN resolution), probes
// GET <url>/health, and verifies token authorization and bucket existence via
// GET <url>/api/v2/buckets?org=...&name=...
func CheckHealth(ctx context.Context, cfg config.InfluxDBConfig) (HealthCheckResult, error) {
	res := HealthCheckResult{
		URL:    strings.TrimRight(strings.TrimSpace(cfg.URL), "/"),
		Org:    strings.TrimSpace(cfg.Org),
		Bucket: strings.TrimSpace(cfg.Bucket),
	}
	params, err := buildInfluxClient(cfg, nil)
	if err != nil {
		res.Error = err.Error()
		return res, err
	}
	defer params.client.CloseIdleConnections()

	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, params.baseURL+"/health", nil)
	if err != nil {
		return res, fmt.Errorf("build influx /health request: %w", err)
	}
	resp, err := params.client.Do(req)
	res.LatencyMS = float64(time.Since(start).Microseconds()) / float64(time.Millisecond/time.Microsecond)
	if err != nil {
		res.Error = err.Error()
		return res, fmt.Errorf("influx /health: %w", err)
	}
	hBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBodyBytes))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res.Error = fmt.Sprintf("/health HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(hBody)))
		return res, errors.New(res.Error)
	}
	res.Healthy = true

	// Verify token + org/bucket visibility via /api/v2/buckets.
	q := url.Values{}
	q.Set("org", params.org)
	q.Set("name", params.bucket)
	bReq, err := http.NewRequestWithContext(ctx, http.MethodGet, params.baseURL+"/api/v2/buckets?"+q.Encode(), nil)
	if err != nil {
		return res, fmt.Errorf("build influx /api/v2/buckets request: %w", err)
	}
	bReq.Header.Set("Authorization", "Token "+params.token)
	bResp, err := params.client.Do(bReq)
	if err != nil {
		res.Error = err.Error()
		return res, fmt.Errorf("influx /api/v2/buckets: %w", err)
	}
	const maxBucketsBodyBytes = 64 << 10
	body, _ := io.ReadAll(io.LimitReader(bResp.Body, maxBucketsBodyBytes))
	_ = bResp.Body.Close()
	if bResp.StatusCode < 200 || bResp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > maxErrBodyBytes {
			snippet = snippet[:maxErrBodyBytes]
		}
		res.Error = fmt.Sprintf("auth/bucket check HTTP %d: %s", bResp.StatusCode, snippet)
		return res, errors.New(res.Error)
	}
	var bucketList struct {
		Buckets []struct {
			Name string `json:"name"`
		} `json:"buckets"`
	}
	if err := json.Unmarshal(body, &bucketList); err != nil {
		res.Error = fmt.Sprintf("decode /api/v2/buckets response: %v", err)
		return res, errors.New(res.Error)
	}
	if len(bucketList.Buckets) == 0 {
		res.Error = fmt.Sprintf("bucket %q not found in org %q", params.bucket, params.org)
		return res, errors.New(res.Error)
	}
	res.AuthOK = true
	return res, nil
}
