// Package control implements the local management IPC between sekid and sekictl
// using HTTP+JSON over a Unix domain socket (Linux/macOS) or Windows Named Pipe.
package control

import (
	"context"
	"time"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/recorder"
	"github.com/otuschhoff/seki/termproto"
)

// EnvControlSocket is the environment variable overriding the default IPC endpoint.
const EnvControlSocket = "SEKI_CONTROL_SOCKET"

// PingResponse is returned by GET /v1/ping.
type PingResponse struct {
	Status         string    `json:"status"`
	Version        string    `json:"version"`
	PID            int       `json:"pid"`
	OS             string    `json:"os"`
	Arch           string    `json:"arch"`
	StartedAt      time.Time `json:"started_at"`
	UptimeSeconds  int64     `json:"uptime_seconds"`
	ClientName     string    `json:"client_name"`
	StreamName     string    `json:"stream_name"`
	TerminalMode   string    `json:"terminal_mode"`
	ReadOnly       bool      `json:"read_only"`
	PendingChanges int       `json:"pending_changes"`
	DroppedPackets uint64    `json:"dropped_packets"`
}

// TerminalModeRequest updates the daemon's outbound operating mode at runtime (POST /v1/mode).
type TerminalModeRequest struct {
	TerminalMode string `json:"terminal_mode"`
}

// TerminalModeResponse reports the active outbound operating mode (GET/POST /v1/mode).
type TerminalModeResponse struct {
	TerminalMode   string `json:"terminal_mode"`
	ReadOnly       bool   `json:"read_only"`
	PendingChanges int    `json:"pending_changes"`
}

// PendingChangesResponse is returned by GET /v1/pending.
type PendingChangesResponse struct {
	Changes []seki.PendingChange `json:"changes"`
}

// PendingDecisionRequest supplies an optional operator note for approve/reject actions.
type PendingDecisionRequest struct {
	Note string `json:"note,omitempty"`
}

// TerminalInfo combines static TerminalConfig and live TerminalHealth.
type TerminalInfo struct {
	Name                string    `json:"name"`
	TerminalID          string    `json:"terminal_id"`
	Address             string    `json:"address"`
	IP                  string    `json:"ip"`
	Port                int       `json:"port"`
	GID                 int       `json:"gid"`
	DID                 int       `json:"did"`
	DeviceRangeStart    int       `json:"device_range_start"`
	DeviceRangeEnd      int       `json:"device_range_end"`
	Model               string    `json:"model"`
	ProgramNumber       string    `json:"program_number,omitempty"`
	DSTExtended         bool      `json:"dst_extended"`
	DSTExtendedOverride *bool     `json:"dst_extended_override,omitempty"`
	Color               string    `json:"color,omitempty"`
	BPS                 int       `json:"bps"`
	Mode                int       `json:"mode"`
	Type                int       `json:"type"`
	Flags               int       `json:"flags"`
	Encoding            string    `json:"encoding"`
	Disabled            bool      `json:"disabled"`
	Configured          bool      `json:"configured"`
	Online              bool      `json:"online"`
	LastSeen            time.Time `json:"last_seen,omitzero"`
	LastRecvSeq         uint16    `json:"last_recv_seq"`
	LastSentSeq         uint16    `json:"last_sent_seq"`
	PacketsIn           uint64    `json:"packets_in"`
	PacketsOut          uint64    `json:"packets_out"`
	Retransmits         uint64    `json:"retransmits"`
	BookingsTotal       uint64    `json:"bookings_total"`
	Nacks               uint64    `json:"nacks,omitempty"`
	ConfigRequests      uint64    `json:"config_requests,omitempty"`
	ConsecutiveTimeouts uint64    `json:"consecutive_timeouts,omitempty"`
	LastAckRTTMs        int64     `json:"last_ack_rtt_ms,omitempty"`
}

// TerminalsResponse is returned by GET /v1/terminals.
type TerminalsResponse struct {
	Terminals []TerminalInfo `json:"terminals"`
}

// TerminalProbeResult holds the outcome of probing one TermProto terminal via
// ICMP echo and/or non-destructive TermProto T8 (or passive status in read-only mode).
type TerminalProbeResult struct {
	TerminalID    string    `json:"terminal_id"`
	Address       string    `json:"address"`
	Name          string    `json:"name"`
	IP            string    `json:"ip"`
	Disabled      bool      `json:"disabled"`
	ReadOnly      bool      `json:"read_only"`
	Reachable     bool      `json:"reachable"`
	Online        bool      `json:"online"`
	AckStatus     uint16    `json:"ack_status,omitempty"`
	LatencyMS     float64   `json:"latency_ms"`
	ICMPReachable *bool     `json:"icmp_reachable,omitempty"`
	ICMPLatencyMS float64   `json:"icmp_latency_ms,omitempty"`
	ICMPError     string    `json:"icmp_error,omitempty"`
	ProgramNumber string    `json:"program_number,omitempty"`
	LastSeen      time.Time `json:"last_seen,omitzero"`
	Error         string    `json:"error,omitempty"`
}

// ProbeOptions selects which reachability checks to run on POST /v1/terminals/probe.
type ProbeOptions struct {
	ICMP bool
	T8   bool
}

// TerminalProbeResponse is returned by POST /v1/terminals/probe.
type TerminalProbeResponse struct {
	Results []TerminalProbeResult `json:"results"`
}

// TerminalResetResponse is returned by POST /v1/terminals/{id}/reset.
type TerminalResetResponse struct {
	TerminalID string `json:"terminal_id"`
	Address    string `json:"address"`
	Name       string `json:"name"`
	IP         string `json:"ip"`
	ReadOnly   bool   `json:"read_only"`
	ResetSent  bool   `json:"reset_sent"`
	Staged     bool   `json:"staged,omitempty"`
}

// ReloadResponse summarizes a hot-reload operation across terminals, doors, or groups/rules.
type ReloadResponse struct {
	Added   int `json:"added"`
	Updated int `json:"updated"`
	Removed int `json:"removed"`
	Total   int `json:"total"`
}

// TerminalReloadResponse is returned by POST /v1/terminals/reload.
type TerminalReloadResponse = ReloadResponse

// DoorReloadResponse is returned by POST /v1/doors/reload.
type DoorReloadResponse = ReloadResponse

// GroupReloadResponse is returned by POST /v1/groups/reload.
type GroupReloadResponse = ReloadResponse

// DBConfigResponse is returned by GET /v1/db/config (always password-redacted).
type DBConfigResponse struct {
	Configured    bool     `json:"configured"`
	Mode          string   `json:"mode,omitempty"`
	Driver        string   `json:"driver,omitempty"`
	Server        string   `json:"server,omitempty"`
	Port          string   `json:"port,omitempty"`
	Database      string   `json:"database,omitempty"`
	Username      string   `json:"username,omitempty"`
	Encrypt       string   `json:"encrypt,omitempty"`
	RedactedDSN   string   `json:"redacted_dsn,omitempty"`
	Timezone      string   `json:"timezone,omitempty"`
	SyncTimes     []string `json:"sync_times,omitempty"`
	StagingDir    string   `json:"staging_dir,omitempty"`
	AuditDir      string   `json:"audit_dir,omitempty"`
	BufferFile    string   `json:"buffer_file,omitempty"`
	WriteAuditLog bool     `json:"write_audit_log"`
	SendDateTime  bool     `json:"send_date_time"`
	SendDST       bool     `json:"send_dst"`
}

// DBHealthResponse is returned by GET /v1/db/health.
type DBHealthResponse struct {
	Configured       bool      `json:"configured"`
	Reachable        bool      `json:"reachable"`
	LatencyMS        float64   `json:"latency_ms"`
	CheckedAt        time.Time `json:"checked_at"`
	Error            string    `json:"error,omitempty"`
	BufferedPending  int64     `json:"buffered_pending"`
	ReplayedTotal    uint64    `json:"replayed_total"`
	BufferFile       string    `json:"buffer_file,omitempty"`
	BufferLastError  string    `json:"buffer_last_error,omitempty"`
	LastReplayAt     time.Time `json:"last_replay_at,omitzero"`
	BookingsReceived uint64    `json:"bookings_received"`
	BookingsStored   uint64    `json:"bookings_stored"`
	SyncsCompleted   uint64    `json:"syncs_completed"`
	SyncsFailed      uint64    `json:"syncs_failed"`
}

// OrdersResponse is returned by GET /v1/orders.
type OrdersResponse struct {
	Orders []orders.Order `json:"orders"`
}

// BadgesResponse is returned by GET /v1/db/badges.
type BadgesResponse struct {
	Badges []timeaccess.BadgeDirectoryEntry `json:"badges"`
}

// DoorInfo describes one physical door/reader (or configured RS-485 sub-terminal
// slot) and its bidirectional mapping to the physical TermProto controller terminal.
type DoorInfo struct {
	Index           int    `json:"index"`                      // TimeAccess TEINDEX (GID*256 + DID)
	DoorID          string `json:"door_id"`                    // 4-digit GID/DID ("0001", "0105", ...)
	Address         string `json:"address"`                    // 2-byte TermProto address ("@A", "AE", ...)
	GID             int    `json:"gid"`                        // TermProto Group ID (0..63)
	DID             int    `json:"did"`                        // TermProto Device ID (0..63)
	Name            string `json:"name,omitempty"`             // TimeAccess dbo.TERMINALS.TEBEZ door name
	Type            string `json:"type,omitempty"`             // TimeAccess dbo.TERMINALS.TEART
	Active          bool   `json:"active"`                     // Active in SQL or config
	AccessEnabled   bool   `json:"access_enabled"`             // TimeAccess TEZUTRITT <> 0
	ControllerID    string `json:"controller_id,omitempty"`    // Parent controller 4-digit ID ("0000", "0100")
	ControllerAddr  string `json:"controller_addr,omitempty"`  // Parent controller 2-byte TermProto addr ("@@", "A@")
	ControllerName  string `json:"controller_name,omitempty"`  // Parent controller name ("SiteA-AC-0000")
	ControllerIP    string `json:"controller_ip,omitempty"`    // Parent controller IPv4 ("192.0.2.101")
	ControllerModel string `json:"controller_model,omitempty"` // Parent controller hardware model
	Source          string `json:"source"`                     // "sql+config", "sql-only", or "config-only"
}

// DoorsResponse is returned by GET /v1/db/doors.
type DoorsResponse struct {
	Doors []DoorInfo `json:"doors"`
}

// AccessGroupDoorRule describes one door/time-window rule within an TimeAccess access group.
type AccessGroupDoorRule struct {
	RuleID         string `json:"rule_id,omitempty"`
	DoorID         string `json:"door_id,omitempty"`
	Address        string `json:"address,omitempty"`
	TerminalIdx    int    `json:"terminal_idx"`
	DoorName       string `json:"door_name,omitempty"`
	ControllerID   string `json:"controller_id,omitempty"`
	ControllerName string `json:"controller_name,omitempty"`
	Wildcard       bool   `json:"wildcard,omitempty"` // true when ZUTERMINAL == 32123 (all access-enabled doors)
	FromHHMM       string `json:"from_hhmm"`
	ToHHMM         string `json:"to_hhmm"`
	DayMask        string `json:"day_mask"`
	Days           string `json:"days"`
	SubReader      string `json:"sub_reader,omitempty"`
	ValidFrom      string `json:"valid_from,omitempty"`
	Source         string `json:"source,omitempty"` // "sql" or "config"
	Disabled       bool   `json:"disabled,omitempty"`
}

// AccessGroupInfo summarizes an TimeAccess access group with its resolved door rules and members.
type AccessGroupInfo struct {
	ID           int                              `json:"id"`
	Code         string                           `json:"code,omitempty"`
	Name         string                           `json:"name"`
	State        string                           `json:"state"` // "active", "deleted", "no-rules", "no-schedule"
	Active       bool                             `json:"active"`
	Deleted      bool                             `json:"deleted"`
	UsersTotal   int                              `json:"users_total"`
	ActiveBadges int                              `json:"active_badges"`
	DoorCount    int                              `json:"door_count"`
	AllDoors     bool                             `json:"all_doors,omitempty"`
	RuleCount    int                              `json:"rule_count"`
	Schedule     string                           `json:"schedule,omitempty"`
	ValidFrom    string                           `json:"valid_from,omitempty"`
	Doors        []AccessGroupDoorRule            `json:"doors,omitempty"`
	Members      []timeaccess.BadgeDirectoryEntry `json:"members,omitempty"`
}

// GroupsResponse is returned by GET /v1/db/groups.
type GroupsResponse struct {
	Groups []AccessGroupInfo `json:"groups"`
}

// RecordingConfigRequest updates raw I/O recording settings at runtime (POST /v1/recording/config).
type RecordingConfigRequest struct {
	Enabled  *bool  `json:"enabled,omitempty"`
	MaxBytes *int64 `json:"max_bytes,omitempty"`
}

// RecordingFilesResponse is returned by GET /v1/recording/files.
type RecordingFilesResponse struct {
	Files []recorder.FileInfo `json:"files"`
}

// RecordingEntriesResponse is returned by GET /v1/recording/entries.
type RecordingEntriesResponse struct {
	Entries []recorder.Entry `json:"entries"`
}

// AuditConfigRequest updates audit trail toggles & retention at runtime (POST /v1/audit/config).
type AuditConfigRequest struct {
	ConfigEnabled   *bool  `json:"config_enabled,omitempty"`
	TerminalEnabled *bool  `json:"terminal_enabled,omitempty"`
	SQLEnabled      *bool  `json:"sql_enabled,omitempty"`
	BridgeEnabled   *bool  `json:"bridge_enabled,omitempty"`
	MaxBytes        *int64 `json:"max_bytes,omitempty"`
}

// AuditFilesResponse is returned by GET /v1/audit/files.
type AuditFilesResponse struct {
	Files []audit.FileInfo `json:"files"`
}

// AuditConfigEntriesResponse is returned by GET /v1/audit/config-entries.
type AuditConfigEntriesResponse struct {
	Entries []audit.ConfigEntry `json:"entries"`
}

// TerminalProber is optionally implemented by DaemonProvider to send active
// non-destructive TermProto T8 probes to terminals over the daemon's UDP socket.
type TerminalProber interface {
	ProbeTerminal(ctx context.Context, addr string) (ackStatus uint16, err error)
}

// TerminalICMPPinger is optionally implemented by DaemonProvider to send IPv4
// ICMP echo pings to terminal controllers (safe in all modes incl. read-only).
type TerminalICMPPinger interface {
	PingTerminalICMP(ctx context.Context, ip string) (time.Duration, error)
}

// AuditTerminalEntriesResponse is returned by GET /v1/audit/terminal-entries.
type AuditTerminalEntriesResponse struct {
	Entries []audit.TerminalEntry `json:"entries"`
}

// AuditSQLEntriesResponse is returned by GET /v1/audit/sql-entries.
type AuditSQLEntriesResponse struct {
	Entries []audit.SQLEntry `json:"entries"`
}

// AuditBridgeEntriesResponse is returned by GET /v1/audit/bridge-entries.
type AuditBridgeEntriesResponse struct {
	Entries []audit.BridgeEntry `json:"entries"`
}

// TerminalModeProvider is optionally implemented by DaemonProvider to inspect
// and switch the outbound terminal operating mode at runtime.
type TerminalModeProvider interface {
	TerminalMode() string
	SetTerminalMode(mode, actor string) (string, error)
}

// PendingChangeProvider is optionally implemented by DaemonProvider to manage
// staged manual-confirm terminal changes.
type PendingChangeProvider interface {
	ListPendingChanges(status string) []seki.PendingChange
	GetPendingChange(id string) (seki.PendingChange, bool)
	PendingChangesCount() int
	ApprovePendingChange(ctx context.Context, id, actor, note string) (seki.PendingChange, error)
	RejectPendingChange(id, actor, note string) (seki.PendingChange, error)
}

// PendingBaselineProvider is optionally implemented by DaemonProvider to accept
// a staged manual-confirm change as the persistent terminal baseline without
// transmitting any UDP packets.
type PendingBaselineProvider interface {
	AcceptPendingBaseline(id, actor, note string) (seki.PendingChange, error)
}

// DaemonProvider exposes live seki.Daemon state to the control server.
type DaemonProvider interface {
	Config() config.Config
	Health() []termproto.TerminalHealth
	ListOrders() []orders.Order
	DroppedPackets() uint64
}

// RecorderProvider is optionally implemented by DaemonProvider to expose raw I/O recording.
type RecorderProvider interface {
	Recorder() *recorder.Recorder
}

// AuditProvider is optionally implemented by DaemonProvider to expose persistent audit trails.
type AuditProvider interface {
	AuditTrail() *audit.Trail
}

// DBProvider optionally exposes TimeAccess SQL configuration, live health, and sync triggers.
type DBProvider interface {
	DBConfig() DBConfigResponse
	DBHealth(ctx context.Context) DBHealthResponse
	TriggerSync(ctx context.Context) error
}

// DBInventoryProvider is optionally implemented by DBProvider to expose live
// badge-to-user and door-to-terminal directory listings from TimeAccess.
type DBInventoryProvider interface {
	ListBadges(ctx context.Context) ([]timeaccess.BadgeDirectoryEntry, error)
	ListSQLTerminals(ctx context.Context) ([]timeaccess.Terminal, error)
}

// DBAccessGroupProvider is optionally implemented by DBProvider to expose live
// access groups and door access rules from TimeAccess.
type DBAccessGroupProvider interface {
	ListAccessGroups(ctx context.Context) ([]timeaccess.AccessGroup, error)
	ListAccessRules(ctx context.Context) ([]timeaccess.AccessRule, error)
}
