package influx

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/termproto"
)

type fakeHealth struct {
	items   []termproto.TerminalHealth
	dropped uint64
}

func (f fakeHealth) StreamHealth() []termproto.TerminalHealth { return f.items }
func (f fakeHealth) DroppedPackets() uint64                   { return f.dropped }

type fakeOrders struct{ total, failed uint64 }

func (f fakeOrders) Metrics() (uint64, uint64) { return f.total, f.failed }

type fakePush struct{ spooled, pushed, filtered, errs uint64 }

func (f fakePush) Metrics() (uint64, uint64, uint64, uint64) {
	return f.spooled, f.pushed, f.filtered, f.errs
}

func TestSenderWriteAndLineProtocol(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		gotAuth  string
		gotQuery string
		gotBody  string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotQuery = r.URL.RawQuery
		gotBody = string(body)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sender, err := NewSender(
		config.InfluxDBConfig{
			Enabled:  true,
			URL:      srv.URL,
			Org:      "example-org",
			Bucket:   "seki",
			Token:    "  secret-token\n", // verify whitespace/newline trimming
			Interval: config.Duration(50 * time.Millisecond),
			Timeout:  config.Duration(2 * time.Second),
		},
		"EXAMPLE",
		"STREAM01",
		fakeHealth{
			items: []termproto.TerminalHealth{
				{
					Name:                "SiteA AC 0000",
					TerminalID:          "0000",
					IP:                  "192.0.2.101",
					Configured:          true,
					Online:              true,
					PacketsIn:           42,
					PacketsOut:          40,
					Retransmits:         1,
					BookingsTotal:       7,
					Nacks:               2,
					ConfigRequests:      3,
					ConsecutiveTimeouts: 1,
					LastAckRTTMs:        14,
					LastSeen:            time.Date(2026, 12, 19, 9, 59, 45, 0, time.UTC),
				},
			},
			dropped: 3,
		},
		fakeOrders{total: 5, failed: 1},
		fakePush{spooled: 9, pushed: 8, filtered: 2, errs: 1},
		logger,
	)
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}
	sender.SetBufferMetrics(fakeBufMetrics{pending: 4, replayed: 19})

	ts := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	if err := sender.SendOnce(context.Background(), ts); err != nil {
		t.Fatalf("SendOnce: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotAuth != "Token secret-token" {
		t.Fatalf("unexpected Authorization header: %q", gotAuth)
	}
	if !strings.Contains(gotQuery, "org=example-org") || !strings.Contains(gotQuery, "bucket=seki") || !strings.Contains(gotQuery, "precision=ns") {
		t.Fatalf("unexpected query: %q", gotQuery)
	}
	for _, want := range []string{
		`seki_terminal,client=EXAMPLE,stream=STREAM01,terminal=SiteA\ AC\ 0000,tid=0000,ip=192.0.2.101 online=1i,configured=1i,packets_in=42u,packets_out=40u,retransmits=1u,bookings_total=7u,nacks=2u,config_requests=3u,consecutive_timeouts=1u,last_ack_rtt_ms=14i,last_seen_age_s=15i`,
		`seki_daemon,client=EXAMPLE,stream=STREAM01 udp_dropped_packets=3u,orders_total=5u,orders_failed=1u,bookings_spooled=9u,bookings_pushed=8u,bookings_filtered=2u,bookings_push_errors=1u,buffer_pending_bookings=4i,buffer_replayed_total=19u`,
	} {
		if !strings.Contains(gotBody, want) {
			t.Fatalf("missing expected line protocol %q in:\n%s", want, gotBody)
		}
	}
}

type fakeBufMetrics struct {
	pending  int64
	replayed uint64
}

func (f fakeBufMetrics) BufferMetrics() (int64, uint64) { return f.pending, f.replayed }

func TestSenderEnvTokenFallback(t *testing.T) {
	t.Setenv(EnvToken, "env-secret-tok\r\n")
	tok := ResolveToken(config.InfluxDBConfig{})
	if tok != "env-secret-tok" {
		t.Fatalf("expected trimmed env token, got %q", tok)
	}
}

func TestSenderLineProtocolEscapesBackslash(t *testing.T) {
	t.Parallel()
	if got := escapeTagValue(`SiteA\AC=1,2 ` + "\r\n"); got != `SiteA\\AC\=1\,2\ ` {
		t.Fatalf("escapeTagValue = %q", got)
	}
	if got := escapeTagValue(""); got != defaultTagValue {
		t.Fatalf("escapeTagValue(empty) = %q, want %q", got, defaultTagValue)
	}
	if got := escapeMeasurement(`seki\prod=1,2 ` + "\n"); got != `seki\\prod=1\,2\ ` {
		t.Fatalf("escapeMeasurement = %q", got)
	}
}

func TestCheckHealthMissingBucket(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"pass"}`))
		case "/api/v2/buckets":
			w.WriteHeader(http.StatusOK)
			if r.URL.Query().Get("name") == "seki" {
				_, _ = w.Write([]byte(`{"buckets":[{"name":"seki"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"buckets":[]}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	okRes, err := CheckHealth(context.Background(), config.InfluxDBConfig{
		Enabled: true, URL: srv.URL, Org: "example-org", Bucket: "seki", Token: "tok",
	})
	if err != nil || !okRes.Healthy || !okRes.AuthOK {
		t.Fatalf("expected healthy+auth OK, got %+v err=%v", okRes, err)
	}

	missRes, err := CheckHealth(context.Background(), config.InfluxDBConfig{
		Enabled: true, URL: srv.URL, Org: "example-org", Bucket: "typo-bucket", Token: "tok",
	})
	if err == nil || !missRes.Healthy || missRes.AuthOK || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected bucket not found error, got %+v err=%v", missRes, err)
	}
}

func TestInfluxControlOnlyTagsAndTokenValidation(t *testing.T) {
	t.Parallel()

	// 1. Embedded CR/LF/NUL in API token fails fast at NewSender.
	for _, badTok := range []string{"tok\r\nX-Injected: 1", "tok\nline2", "tok\x00bad"} {
		_, err := NewSender(config.InfluxDBConfig{
			Enabled: true,
			URL:     "http://127.0.0.1:8086",
			Org:     "org",
			Bucket:  "bkt",
			Token:   badTok,
		}, "CLIENT", "STREAM", nil, nil, nil, nil)
		if err == nil {
			t.Fatalf("expected NewSender to reject control characters in token %q", badTok)
		}
	}

	// 2. Control-only tag/measurement inputs must fall back to non-empty defaults
	//    instead of emitting invalid empty InfluxDB Line Protocol tags ("client=,").
	src := fakeHealth{items: []termproto.TerminalHealth{
		{Name: "\r\n", TerminalID: "\n", IP: "\r", Online: true},
	}}
	s, err := NewSender(config.InfluxDBConfig{
		Enabled:           true,
		URL:               "http://127.0.0.1:8086",
		Org:               "org",
		Bucket:            "bkt",
		Token:             "valid-token",
		MeasurementPrefix: "\r\n",
	}, "\r\n", "\n", src, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}
	lp := string(s.FormatLineProtocol(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)))
	if !strings.HasPrefix(lp, "seki_terminal,client=unknown,stream=unknown,terminal=unknown,tid=unknown,ip=unknown ") {
		t.Fatalf("unexpected Line Protocol fallback for control-only inputs:\n%s", lp)
	}
}
