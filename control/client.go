package control

import (
	"bufio"
	"bytes"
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

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/adapters/timeaccess/engine"
	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/recorder"
)

const (
	clientRequestTimeout    = 15 * time.Second
	maxControlResponseBytes = 4 << 20 // 4 MiB safety cap on IPC JSON responses
	eventScanInitBuf        = 4 * 1024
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

// Close releases any idle IPC connections held by the client's transport.
func (c *Client) Close() {
	if c == nil || c.http == nil {
		return
	}
	c.http.CloseIdleConnections()
}

// Ping checks whether sekid is reachable and returns runtime metadata.
func (c *Client) Ping(ctx context.Context) (PingResponse, error) {
	var resp PingResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/ping", nil, &resp)
	return resp, err
}

// ListTerminals returns all configured terminals with live health counters.
func (c *Client) ListTerminals(ctx context.Context) ([]TerminalInfo, error) {
	var resp TerminalsResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/terminals", nil, &resp)
	return resp.Terminals, err
}

// GetTerminal returns detailed info for one terminal matched by ID, Name, Address, or IP.
func (c *Client) GetTerminal(ctx context.Context, id string) (TerminalInfo, error) {
	var resp TerminalInfo
	err := c.doJSON(ctx, http.MethodGet, "/v1/terminals/"+url.PathEscape(id), nil, &resp)
	return resp, err
}

// ProbeTerminals sends an active ICMP + TermProto T8 reachability probe via sekid
// to one terminal (when id != "") or all configured terminals (when id == "").
func (c *Client) ProbeTerminals(ctx context.Context, id string) ([]TerminalProbeResult, error) {
	return c.ProbeTerminalsWithOptions(ctx, id, ProbeOptions{ICMP: true, T8: true})
}

// ProbeTerminalsWithOptions probes terminals using the requested ICMP and/or T8 checks.
func (c *Client) ProbeTerminalsWithOptions(ctx context.Context, id string, opts ProbeOptions) ([]TerminalProbeResult, error) {
	q := url.Values{}
	if id = strings.TrimSpace(id); id != "" {
		q.Set("id", id)
	}
	q.Set("icmp", strconv.FormatBool(opts.ICMP))
	q.Set("t8", strconv.FormatBool(opts.T8))
	path := "/v1/terminals/probe?" + q.Encode()
	var resp TerminalProbeResponse
	err := c.doJSON(ctx, http.MethodPost, path, nil, &resp)
	return resp.Results, err
}

// ResetTerminal sends a 4-byte TermProto BlockReset (0x0003) via sekid to force
// the matched controller into a fresh ConfigRequest -> ConfigData re-handshake.
func (c *Client) ResetTerminal(ctx context.Context, id string) (TerminalResetResponse, error) {
	var resp TerminalResetResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/terminals/"+url.PathEscape(strings.TrimSpace(id))+"/reset", nil, &resp)
	return resp, err
}

// ReloadTerminals requests sekid to reload terminal definitions from its config file.
func (c *Client) ReloadTerminals(ctx context.Context) (TerminalReloadResponse, error) {
	var resp TerminalReloadResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/terminals/reload", nil, &resp)
	return resp, err
}

// ReloadDoors requests sekid to reload door and terminal definitions from its config file.
func (c *Client) ReloadDoors(ctx context.Context) (DoorReloadResponse, error) {
	var resp DoorReloadResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/doors/reload", nil, &resp)
	return resp, err
}

// ReloadGroups requests sekid to reload access-rule definitions from its config file.
func (c *Client) ReloadGroups(ctx context.Context) (GroupReloadResponse, error) {
	var resp GroupReloadResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/groups/reload", nil, &resp)
	return resp, err
}

// DBConfig returns the redacted TimeAccess SQL connection configuration.
func (c *Client) DBConfig(ctx context.Context) (DBConfigResponse, error) {
	var resp DBConfigResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/db/config", nil, &resp)
	return resp, err
}

// DBHealth returns live TimeAccess SQL connectivity and catch-up buffer metrics.
func (c *Client) DBHealth(ctx context.Context) (DBHealthResponse, error) {
	var resp DBHealthResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/db/health", nil, &resp)
	return resp, err
}

// TriggerDBSync requests an immediate TimeAccess provisioning provisioning sync.
func (c *Client) TriggerDBSync(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/db/sync", nil, nil)
}

// ListBadges returns badge-to-user mappings from TimeAccess.
func (c *Client) ListBadges(ctx context.Context) ([]timeaccess.BadgeDirectoryEntry, error) {
	var resp BadgesResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/db/badges", nil, &resp)
	return resp.Badges, err
}

// ListDoors returns bidirectional door-to-terminal mappings (merging SQL + seki config).
func (c *Client) ListDoors(ctx context.Context) ([]DoorInfo, error) {
	var resp DoorsResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/db/doors", nil, &resp)
	return resp.Doors, err
}

// ListGroups returns TimeAccess access groups with resolved door rules and badge/user counts.
func (c *Client) ListGroups(ctx context.Context) ([]AccessGroupInfo, error) {
	var resp GroupsResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/db/groups", nil, &resp)
	return resp.Groups, err
}

// ListOrders returns retained Seki orders.
func (c *Client) ListOrders(ctx context.Context) (OrdersResponse, error) {
	var resp OrdersResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/orders", nil, &resp)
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
		return fmt.Errorf("build event stream request: %w", err)
	}
	res, err := c.streamHTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("connect to sekid event stream at %q: %w", c.endpoint, err)
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode >= http.StatusBadRequest {
		body, _ := io.ReadAll(io.LimitReader(res.Body, maxControlResponseBytes))
		return fmt.Errorf("sekid events (%d): %s", res.StatusCode, strings.TrimSpace(string(body)))
	}

	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, eventScanInitBuf), maxEventLineBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return fmt.Errorf("decode sekid event: %w", err)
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

// RecordingStatus returns live raw I/O recorder status.
func (c *Client) RecordingStatus(ctx context.Context) (recorder.Status, error) {
	var resp recorder.Status
	err := c.doJSON(ctx, http.MethodGet, "/v1/recording/status", nil, &resp)
	return resp, err
}

// SetRecordingConfig updates raw I/O recorder enable/disable and max storage at runtime.
func (c *Client) SetRecordingConfig(ctx context.Context, req RecordingConfigRequest) (recorder.Status, error) {
	var resp recorder.Status
	err := c.doJSON(ctx, http.MethodPost, "/v1/recording/config", req, &resp)
	return resp, err
}

// RecordingFiles lists rotated raw I/O recording segment files.
func (c *Client) RecordingFiles(ctx context.Context) ([]recorder.FileInfo, error) {
	var resp RecordingFilesResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/recording/files", nil, &resp)
	return resp.Files, err
}

// RecordingEntries fetches raw I/O entries from a specific file or latest segments.
func (c *Client) RecordingEntries(ctx context.Context, fileName string, limit int, dirFilter string) ([]recorder.Entry, error) {
	q := url.Values{}
	if fileName != "" {
		q.Set("file", fileName)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if dirFilter != "" {
		q.Set("dir", dirFilter)
	}
	path := "/v1/recording/entries"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var resp RecordingEntriesResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, &resp)
	return resp.Entries, err
}

// AuditStatus returns live audit trail toggle state and storage stats.
func (c *Client) AuditStatus(ctx context.Context) (audit.Status, error) {
	var resp audit.Status
	err := c.doJSON(ctx, http.MethodGet, "/v1/audit/status", nil, &resp)
	return resp, err
}

// SetAuditConfig updates audit trail runtime toggles and storage cap.
func (c *Client) SetAuditConfig(ctx context.Context, req AuditConfigRequest) (audit.Status, error) {
	var resp audit.Status
	err := c.doJSON(ctx, http.MethodPost, "/v1/audit/config", req, &resp)
	return resp, err
}

// AuditFiles lists daily audit NDJSON files (stream: "config", "terminal", or "").
func (c *Client) AuditFiles(ctx context.Context, stream string) ([]audit.FileInfo, error) {
	path := "/v1/audit/files"
	if stream != "" {
		path += "?stream=" + url.QueryEscape(stream)
	}
	var resp AuditFilesResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, &resp)
	return resp.Files, err
}

func buildAuditEntriesPath(basePath, fileName string, limit int, terminal, badge, kind string) string {
	q := url.Values{}
	if fileName != "" {
		q.Set("file", fileName)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if terminal != "" {
		q.Set("terminal", terminal)
	}
	if badge != "" {
		q.Set("badge", badge)
	}
	if kind != "" {
		q.Set("type", kind)
	}
	if enc := q.Encode(); enc != "" {
		return basePath + "?" + enc
	}
	return basePath
}

// AuditConfigEntries fetches authorization/config change audit entries.
func (c *Client) AuditConfigEntries(ctx context.Context, fileName string, limit int, terminal, badge, changeType string) ([]audit.ConfigEntry, error) {
	path := buildAuditEntriesPath("/v1/audit/config-entries", fileName, limit, terminal, badge, changeType)
	var resp AuditConfigEntriesResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, &resp)
	return resp.Entries, err
}

// AuditTerminalEntries fetches terminal-originated swipe/timelog audit entries.
func (c *Client) AuditTerminalEntries(ctx context.Context, fileName string, limit int, terminal, badge, eventType string) ([]audit.TerminalEntry, error) {
	path := buildAuditEntriesPath("/v1/audit/terminal-entries", fileName, limit, terminal, badge, eventType)
	var resp AuditTerminalEntriesResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, &resp)
	return resp.Entries, err
}

func buildStreamAuditPath(basePath, fileName string, limit int, filterKey, filterVal string, errorsOnly bool) string {
	q := url.Values{}
	if fileName != "" {
		q.Set("file", fileName)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if filterVal != "" {
		q.Set(filterKey, filterVal)
	}
	if errorsOnly {
		q.Set("errors_only", "true")
	}
	if enc := q.Encode(); enc != "" {
		return basePath + "?" + enc
	}
	return basePath
}

// AuditSQLEntries fetches SQL query execution audit entries.
func (c *Client) AuditSQLEntries(ctx context.Context, fileName string, limit int, opFilter string, errorsOnly bool) ([]audit.SQLEntry, error) {
	path := buildStreamAuditPath("/v1/audit/sql-entries", fileName, limit, "op", opFilter, errorsOnly)
	var resp AuditSQLEntriesResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, &resp)
	return resp.Entries, err
}

// AuditBridgeEntries fetches LegacyBridge interaction audit entries.
func (c *Client) AuditBridgeEntries(ctx context.Context, fileName string, limit int, channelFilter string, errorsOnly bool) ([]audit.BridgeEntry, error) {
	path := buildStreamAuditPath("/v1/audit/bridge-entries", fileName, limit, "channel", channelFilter, errorsOnly)
	var resp AuditBridgeEntriesResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, &resp)
	return resp.Entries, err
}

// TerminalMode queries the daemon's active outbound terminal operating mode.
func (c *Client) TerminalMode(ctx context.Context) (TerminalModeResponse, error) {
	var resp TerminalModeResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/mode", nil, &resp)
	return resp, err
}

// SetTerminalMode updates the daemon's outbound operating mode at runtime.
func (c *Client) SetTerminalMode(ctx context.Context, mode string) (TerminalModeResponse, error) {
	var resp TerminalModeResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/mode", TerminalModeRequest{TerminalMode: mode}, &resp)
	return resp, err
}

// ListPendingChanges fetches staged manual-confirm changes (optionally filtered by status).
func (c *Client) ListPendingChanges(ctx context.Context, status string) ([]seki.PendingChange, error) {
	path := "/v1/pending"
	if strings.TrimSpace(status) != "" {
		path += "?status=" + url.QueryEscape(strings.TrimSpace(status))
	}
	var resp PendingChangesResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, &resp)
	return resp.Changes, err
}

// GetPendingChange fetches one staged manual-confirm change with its full raw record batches.
func (c *Client) GetPendingChange(ctx context.Context, id string) (seki.PendingChange, error) {
	var resp seki.PendingChange
	err := c.doJSON(ctx, http.MethodGet, "/v1/pending/"+url.PathEscape(strings.TrimSpace(id)), nil, &resp)
	return resp, err
}

// ApprovePendingChange confirms and transmits a staged manual-confirm change to terminals.
func (c *Client) ApprovePendingChange(ctx context.Context, id, note string) (seki.PendingChange, error) {
	var resp seki.PendingChange
	err := c.doJSON(ctx, http.MethodPost, "/v1/pending/"+url.PathEscape(strings.TrimSpace(id))+"/approve", PendingDecisionRequest{Note: note}, &resp)
	return resp, err
}

// RejectPendingChange discards a staged manual-confirm change without transmitting it.
func (c *Client) RejectPendingChange(ctx context.Context, id, note string) (seki.PendingChange, error) {
	var resp seki.PendingChange
	err := c.doJSON(ctx, http.MethodPost, "/v1/pending/"+url.PathEscape(strings.TrimSpace(id))+"/reject", PendingDecisionRequest{Note: note}, &resp)
	return resp, err
}

// AcceptPendingBaseline marks a staged manual-confirm change as the persistent
// terminal baseline without transmitting any UDP packets.
func (c *Client) AcceptPendingBaseline(ctx context.Context, id, note string) (seki.PendingChange, error) {
	var resp seki.PendingChange
	err := c.doJSON(ctx, http.MethodPost, "/v1/pending/"+url.PathEscape(strings.TrimSpace(id))+"/baseline", PendingDecisionRequest{Note: note}, &resp)
	return resp, err
}

// CreateTerminal appends a terminal config entry, validates/persists seki.yaml, and hot-reloads sekid.
func (c *Client) CreateTerminal(ctx context.Context, tc config.TerminalConfig) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/config/terminals", tc, &resp)
	return resp, err
}

// UpdateTerminal replaces an existing terminal config entry identified by id and hot-reloads sekid.
func (c *Client) UpdateTerminal(ctx context.Context, id string, tc config.TerminalConfig) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodPut, "/v1/config/terminals/"+url.PathEscape(strings.TrimSpace(id)), tc, &resp)
	return resp, err
}

// DeleteTerminal removes a terminal config entry identified by id and hot-reloads sekid.
func (c *Client) DeleteTerminal(ctx context.Context, id string) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodDelete, "/v1/config/terminals/"+url.PathEscape(strings.TrimSpace(id)), nil, &resp)
	return resp, err
}

// CreateDoor appends a door config override, persists seki.yaml, and hot-reloads sekid.
func (c *Client) CreateDoor(ctx context.Context, dc config.DoorConfig) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/config/doors", dc, &resp)
	return resp, err
}

// UpdateDoor replaces an existing door config override identified by id and hot-reloads sekid.
func (c *Client) UpdateDoor(ctx context.Context, id string, dc config.DoorConfig) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodPut, "/v1/config/doors/"+url.PathEscape(strings.TrimSpace(id)), dc, &resp)
	return resp, err
}

// DeleteDoor removes a door config override identified by id and hot-reloads sekid.
func (c *Client) DeleteDoor(ctx context.Context, id string) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodDelete, "/v1/config/doors/"+url.PathEscape(strings.TrimSpace(id)), nil, &resp)
	return resp, err
}

// CreateAccessGroup appends a config-managed access group, persists seki.yaml, and hot-reloads sekid.
func (c *Client) CreateAccessGroup(ctx context.Context, gc config.AccessGroupConfig) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/config/groups", gc, &resp)
	return resp, err
}

// UpdateAccessGroup replaces an existing config-managed access group identified by id and hot-reloads sekid.
func (c *Client) UpdateAccessGroup(ctx context.Context, id int, gc config.AccessGroupConfig) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodPut, "/v1/config/groups/"+strconv.Itoa(id), gc, &resp)
	return resp, err
}

// DeleteAccessGroup removes a config-managed access group identified by id and hot-reloads sekid.
func (c *Client) DeleteAccessGroup(ctx context.Context, id int) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodDelete, "/v1/config/groups/"+strconv.Itoa(id), nil, &resp)
	return resp, err
}

// CreateAccessRule appends a config-managed door access rule, persists seki.yaml, and hot-reloads sekid.
func (c *Client) CreateAccessRule(ctx context.Context, rc config.AccessRuleConfig) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/config/rules", rc, &resp)
	return resp, err
}

// UpdateAccessRule replaces an existing config-managed access rule identified by id and hot-reloads sekid.
func (c *Client) UpdateAccessRule(ctx context.Context, id string, rc config.AccessRuleConfig) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodPut, "/v1/config/rules/"+url.PathEscape(strings.TrimSpace(id)), rc, &resp)
	return resp, err
}

// DeleteAccessRule removes a config-managed access rule identified by id and hot-reloads sekid.
func (c *Client) DeleteAccessRule(ctx context.Context, id string) (ReloadResponse, error) {
	var resp ReloadResponse
	err := c.doJSON(ctx, http.MethodDelete, "/v1/config/rules/"+url.PathEscape(strings.TrimSpace(id)), nil, &resp)
	return resp, err
}

// Jobs returns the live status of all modular TimeEngine components.
func (c *Client) Jobs(ctx context.Context) ([]engine.JobStatus, error) {
	var resp []engine.JobStatus
	err := c.doJSON(ctx, http.MethodGet, "/v1/jobs", nil, &resp)
	return resp, err
}

// JobRuns returns the recent run history for a single TimeEngine component.
func (c *Client) JobRuns(ctx context.Context, id string, limit int) ([]engine.JobRun, error) {
	q := "/v1/jobs/" + url.PathEscape(strings.TrimSpace(id)) + "/runs"
	if limit > 0 {
		q += "?limit=" + strconv.Itoa(limit)
	}
	var resp []engine.JobRun
	err := c.doJSON(ctx, http.MethodGet, q, nil, &resp)
	return resp, err
}

// SetJobConfig updates a TimeEngine component's enablement, dry-run mode, schedule, or log level.
func (c *Client) SetJobConfig(ctx context.Context, id string, upd engine.JobConfigUpdate) (engine.JobStatus, error) {
	var resp engine.JobStatus
	err := c.doJSON(ctx, http.MethodPost, "/v1/jobs/"+url.PathEscape(strings.TrimSpace(id))+"/config", upd, &resp)
	return resp, err
}

// TriggerJob manually runs a TimeEngine component on demand.
func (c *Client) TriggerJob(ctx context.Context, id string, dryRun *bool) (engine.JobRun, error) {
	var resp engine.JobRun
	err := c.doJSON(ctx, http.MethodPost, "/v1/jobs/"+url.PathEscape(strings.TrimSpace(id))+"/trigger", JobTriggerRequest{DryRun: dryRun}, &resp)
	return resp, err
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody any, dst any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://sekid"+path, bodyReader)
	if err != nil {
		return fmt.Errorf("build control IPC request %s %s: %w", method, path, err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if actor := ActorFromContext(ctx); actor != "" {
		req.Header.Set(HeaderActor, actor)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("connect to sekid at %q: %w", c.endpoint, err)
	}
	defer func() { _ = res.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(res.Body, maxControlResponseBytes))
	if err != nil {
		return fmt.Errorf("read sekid response: %w", err)
	}
	if res.StatusCode >= http.StatusBadRequest {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errBody) == nil && errBody.Error != "" {
			return &APIError{StatusCode: res.StatusCode, Message: errBody.Error}
		}
		return &APIError{StatusCode: res.StatusCode, Message: strings.TrimSpace(string(body))}
	}
	if dst != nil {
		if err := json.Unmarshal(body, dst); err != nil {
			return fmt.Errorf("decode sekid response: %w", err)
		}
	}
	return nil
}
