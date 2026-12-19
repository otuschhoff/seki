package control

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	clientRequestTimeout    = 15 * time.Second
	maxControlResponseBytes = 4 << 20 // 4 MiB safety cap on IPC JSON responses
	maxEventLineBytes       = 256 * 1024
)

// Client talks to a local sekid instance over its Unix socket or Windows Named Pipe.
type Client struct {
	endpoint   string
	http       *http.Client
	streamHTTP *http.Client
}

// NewClient constructs a control IPC client targeting endpoint (or DefaultEndpoint() if empty).
func NewClient(endpoint string) *Client {
	if strings.TrimSpace(endpoint) == "" {
		endpoint = DefaultEndpoint()
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialIPC(ctx, endpoint)
		},
		DisableCompression: true,
	}
	return &Client{
		endpoint: endpoint,
		http: &http.Client{
			Transport: tr,
			Timeout:   clientRequestTimeout,
		},
		streamHTTP: &http.Client{
			Transport: tr,
		},
	}
}

// Endpoint returns the IPC socket/pipe path used by this client.
func (c *Client) Endpoint() string {
	return c.endpoint
}

// Ping checks whether sekid is reachable and returns runtime metadata.
func (c *Client) Ping(ctx context.Context) (PingResponse, error) {
	var resp PingResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/ping", &resp)
	return resp, err
}

// ListTerminals returns all configured terminals with live health counters.
func (c *Client) ListTerminals(ctx context.Context) ([]TerminalInfo, error) {
	var resp TerminalsResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/terminals", &resp)
	return resp.Terminals, err
}

// GetTerminal returns detailed info for one terminal matched by ID, Name, Address, or IP.
func (c *Client) GetTerminal(ctx context.Context, id string) (TerminalInfo, error) {
	var resp TerminalInfo
	err := c.doJSON(ctx, http.MethodGet, "/v1/terminals/"+url.PathEscape(id), &resp)
	return resp, err
}

// DBConfig returns the redacted TimeAccess SQL connection configuration.
func (c *Client) DBConfig(ctx context.Context) (DBConfigResponse, error) {
	var resp DBConfigResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/db/config", &resp)
	return resp, err
}

// DBHealth returns live TimeAccess SQL connectivity and catch-up buffer metrics.
func (c *Client) DBHealth(ctx context.Context) (DBHealthResponse, error) {
	var resp DBHealthResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/db/health", &resp)
	return resp, err
}

// TriggerDBSync requests an immediate TimeAccess provisioning provisioning sync.
func (c *Client) TriggerDBSync(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/db/sync", nil)
}

// ListOrders returns retained Seki orders.
func (c *Client) ListOrders(ctx context.Context) (OrdersResponse, error) {
	var resp OrdersResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/orders", &resp)
	return resp, err
}

// StreamEvents connects to GET /v1/events and invokes onEvent for each streamed
// daemon event until ctx is canceled, onEvent returns an error, or sekid closes the stream.
func (c *Client) StreamEvents(ctx context.Context, opts EventStreamOptions, onEvent func(Event) error) error {
	q := url.Values{}
	if opts.History > 0 {
		q.Set("history", strconv.Itoa(opts.History))
	}
	if strings.TrimSpace(opts.MinLevel) != "" {
		q.Set("level", strings.TrimSpace(opts.MinLevel))
	}
	if strings.TrimSpace(opts.Component) != "" {
		q.Set("component", strings.TrimSpace(opts.Component))
	}
	target := "http://sekid/v1/events"
	if enc := q.Encode(); enc != "" {
		target += "?" + enc
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	res, err := c.streamHTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("connect to sekid event stream at %q: %w", c.endpoint, err)
	}
	defer res.Body.Close()

	if res.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, maxControlResponseBytes))
		return fmt.Errorf("sekid events (%d): %s", res.StatusCode, strings.TrimSpace(string(body)))
	}

	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 4096), maxEventLineBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if onEvent != nil {
			if err := onEvent(ev); err != nil {
				return err
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return sc.Err()
}

func (c *Client) doJSON(ctx context.Context, method, path string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://sekid"+path, nil)
	if err != nil {
		return err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("connect to sekid at %q: %w", c.endpoint, err)
	}
	defer res.Body.Close()

	body, err := io.ReadAll(io.LimitReader(res.Body, maxControlResponseBytes))
	if err != nil {
		return fmt.Errorf("read sekid response: %w", err)
	}
	if res.StatusCode >= 400 {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errBody) == nil && errBody.Error != "" {
			return fmt.Errorf("sekid (%d): %s", res.StatusCode, errBody.Error)
		}
		return fmt.Errorf("sekid (%d): %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	if dst != nil {
		if err := json.Unmarshal(body, dst); err != nil {
			return fmt.Errorf("decode sekid response: %w", err)
		}
	}
	return nil
}
