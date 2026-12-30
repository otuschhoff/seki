// Package config defines the runtime configuration schema, defaults,
// validation, and optional stream*.ini stream import helpers.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/otuschhoff/seki/charset"
)

// TermProto protocol and serial-adapter configuration constants (56-byte ConfigData block).
const (
	TermProtoAddrBase = '@' // ASCII 64; 2-byte address is (64+GID, 64+DID)
	MaxTermProtoID    = 63
	BackupTimeLayout  = "15:04"

	DefaultUDPPort          = 30464
	DefaultBPS              = 9600
	DefaultPollTimeoutMS    = 500
	DefaultOrdersFileName   = "orders.json"
	DefaultBaselineFileName = "terminal_baseline.json"
	DefaultRecordingsDir    = "recordings"
	DefaultAuditDir         = "audit"
	DefaultTimezone         = "Europe/Berlin"
	ShutdownModeOnline      = "Online"
	ShutdownModeOffline     = "Offline"
	ShutdownModeAutonomous  = "Autonomous"

	ModeBase       = 3 // mandatory base bits (0x03) set in ConfigData wire mode field
	ModeDataBits7  = 8
	ModeDataBits8  = 12
	ModeParityNone = 0
	ModeParityOdd  = 16
	ModeParityEven = 48
	ModeStopBits1  = 64
	ModeStopBits2  = 192
	Mode7E1        = ModeBase | ModeDataBits7 | ModeParityEven | ModeStopBits1 // 123 (0x7B)

	TypeRS232         = 0
	TypeRS485FourWire = 1
	TypeRS485TwoWire  = 3

	FlagIgnoreURecord  = 2
	FlagContentionMode = 4
	FlagDisableStatus  = 8
	FlagSubtermSupport = 16

	// DefaultReconnectDelay is the default reconnect backoff for outbound app_push.
	DefaultReconnectDelay = 5 * time.Second
	// DefaultResponseTimeout is the default ACK read timeout for outbound app_push.
	DefaultResponseTimeout = 10 * time.Second
	// DefaultInfluxInterval is the default push interval for InfluxDB v2 metrics.
	DefaultInfluxInterval = 30 * time.Second
	// DefaultInfluxTimeout is the default HTTP timeout for InfluxDB v2 writes.
	DefaultInfluxTimeout = 10 * time.Second
	// DefaultAckTimeout is the default TermProto UDP DataAck timeout.
	DefaultAckTimeout = 3 * time.Second
	// DefaultMaxRetries is the default TermProto UDP DataEleven retransmit count.
	DefaultMaxRetries = 3
	// DefaultAliveTimeout is the default inactivity window before a terminal is marked offline.
	DefaultAliveTimeout = 60 * time.Second
)

// Duration is a [time.Duration] that marshals/unmarshals as a Go duration string (e.g. "3s").
type Duration time.Duration

// MarshalJSON encodes Duration as a quoted Go duration string.
func (d Duration) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(time.Duration(d).String())
	if err != nil {
		return nil, fmt.Errorf("marshal duration: %w", err)
	}
	return b, nil
}

// UnmarshalJSON decodes a Go duration string (or integer nanoseconds) into Duration.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		if s == "" {
			*d = 0
			return nil
		}
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("invalid duration %q: %w", s, err)
		}
		*d = Duration(parsed)
		return nil
	}
	var ns int64
	if err := json.Unmarshal(b, &ns); err != nil {
		return fmt.Errorf("duration must be a string (e.g. \"5s\"): %w", err)
	}
	*d = Duration(ns)
	return nil
}

// Std returns the underlying [time.Duration].
func (d Duration) Std() time.Duration {
	return time.Duration(d)
}

// Terminal operating mode constants for [Config.TerminalMode].
const (
	// TerminalModeActive transmits all scheduled, triggered, and admin terminal changes immediately.
	TerminalModeActive = "active"
	// TerminalModeManualConfirm stages outbound terminal changes in a pending queue for explicit
	// operator inspection and approval before anything is transmitted to controllers.
	TerminalModeManualConfirm = "manual-confirm"
	// TerminalModeReadOnly suppresses all outbound terminal changes and SQL sync/queue polling.
	TerminalModeReadOnly = "read-only"
)

// NormalizeTerminalMode validates and normalizes a terminal operating mode string.
func NormalizeTerminalMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", TerminalModeActive:
		return TerminalModeActive, nil
	case TerminalModeManualConfirm, "manual", "confirm":
		return TerminalModeManualConfirm, nil
	case TerminalModeReadOnly, "readonly":
		return TerminalModeReadOnly, nil
	default:
		return "", fmt.Errorf("invalid terminal_mode %q (want %q, %q, or %q)",
			raw, TerminalModeActive, TerminalModeManualConfirm, TerminalModeReadOnly)
	}
}

// Config is the top-level configuration for seki.
type Config struct {
	ClientName       string              `json:"client_name"`
	StreamName       string              `json:"stream_name"`
	HostIP           string              `json:"host_ip"`
	Timezone         string              `json:"timezone,omitempty"` // IANA timezone for U1/DST terminal records (e.g. "Europe/Berlin"; empty = time.Local)
	UDPListen        string              `json:"udp_listen"`
	HelperListen     string              `json:"helper_listen"`
	HelperAllowedIPs []string            `json:"helper_allowed_ips,omitempty"` // optional peer IP allowlist for helper_listen (e.g. ["127.0.0.1", "192.0.2.10"])
	ControlSocket    string              `json:"control_socket,omitempty"`     // Unix socket path (Linux/macOS) or Windows named pipe (e.g. `\\.\pipe\sekid`)
	DataDir          string              `json:"data_dir"`
	StagingDir       string              `json:"staging_dir"`
	ReadOnly         bool                `json:"read_only_terminals"`
	TerminalMode     string              `json:"terminal_mode,omitempty"` // "active" (default), "manual-confirm", or "read-only"
	PendingFilter    PendingFilterConfig `json:"pending_filter,omitzero"` // optional suppression policies for manual-confirm delta filtering
	ShutdownMode     string              `json:"shutdown_operating_mode"` // "Offline" (" T1"), "Online" (" T0"), "Autonomous" (" T2"), or ""
	BackupTime       string              `json:"nightly_backup_time"`     // "HH:MM" in Timezone, e.g. "04:00"
	Logging          LoggingConfig       `json:"logging,omitzero"`
	InfluxDB         InfluxDBConfig      `json:"influxdb,omitzero"`
	Recording        RawRecordingConfig  `json:"recording,omitzero"`
	Audit            AuditConfig         `json:"audit,omitzero"`
	Keepalive        KeepaliveConfig     `json:"keepalive,omitzero"`
	AppPush          AppPushConfig       `json:"app_push"`
	Timings          TimingConfig        `json:"timings"`
	Terminals        []TerminalConfig    `json:"terminals"`
	Doors            []DoorConfig        `json:"doors,omitempty"`
	AccessGroups     []AccessGroupConfig `json:"access_groups,omitempty"`
	AccessRules      []AccessRuleConfig  `json:"access_rules,omitempty"`
}

// EffectiveTerminalMode returns the resolved operating mode for c, preserving
// backwards compatibility with legacy read_only_terminals: true configurations.
func (c Config) EffectiveTerminalMode() string {
	if strings.TrimSpace(c.TerminalMode) != "" {
		if m, err := NormalizeTerminalMode(c.TerminalMode); err == nil {
			return m
		}
	}
	if c.ReadOnly {
		return TerminalModeReadOnly
	}
	return TerminalModeActive
}

// RecordingDir returns the resolved raw I/O recordings directory.
func (c Config) RecordingDir() string {
	if d := strings.TrimSpace(c.Recording.Dir); d != "" {
		return d
	}
	return filepath.Join(c.DataDir, DefaultRecordingsDir)
}

// AuditDir returns the resolved audit trail directory.
func (c Config) AuditDir() string {
	if d := strings.TrimSpace(c.Audit.Dir); d != "" {
		return d
	}
	return filepath.Join(c.DataDir, DefaultAuditDir)
}

// OrdersPath returns the path to the persistent orders store JSON file.
func (c Config) OrdersPath() string {
	return filepath.Join(c.DataDir, DefaultOrdersFileName)
}

// BaselinePath returns the path to the persistent per-terminal baseline state JSON file.
func (c Config) BaselinePath() string {
	return filepath.Join(c.DataDir, DefaultBaselineFileName)
}

// PendingFilterConfig controls optional suppression rules when assessing
// incoming outbound terminal changes in manual-confirm mode.
type PendingFilterConfig struct {
	// IgnoreBalanceOnly auto-skips MasterRecordDownload waves when the only
	// differences vs. baseline are employee on-screen flextime/vacation balances
	// (no badge adds, revokes, access-group, tariff, or name changes).
	IgnoreBalanceOnly bool `json:"ignore_balance_only,omitempty"`
	// IgnoreClockSync auto-skips routine DateTimeWrite clock-sync orders in
	// manual-confirm mode so only access, parameter, and DST changes queue.
	IgnoreClockSync bool `json:"ignore_clock_sync,omitempty"`
}

// InfluxDBConfig configures an optional InfluxDB v2 Line Protocol HTTP sender
// (POST <url>/api/v2/write?org=<org>&bucket=<bucket>&precision=ns).
type InfluxDBConfig struct {
	Enabled            bool     `json:"enabled,omitempty"`
	URL                string   `json:"url,omitempty"`                  // e.g. "https://influx.example.com:8086"
	Org                string   `json:"org,omitempty"`                  // InfluxDB v2 organization
	Bucket             string   `json:"bucket,omitempty"`               // InfluxDB v2 bucket
	Token              string   `json:"token,omitempty"`                // API token (or set SEKI_INFLUX_TOKEN env var)
	MeasurementPrefix  string   `json:"measurement_prefix,omitempty"`   // default "seki"
	Interval           Duration `json:"interval,omitempty"`             // push interval (default 30s)
	Timeout            Duration `json:"timeout,omitempty"`              // HTTP write timeout (default 10s)
	InsecureSkipVerify bool     `json:"insecure_skip_verify,omitempty"` // skip TLS certificate verification (dev/self-signed only)
}

// RawRecordingConfig configures rotating raw UDP I/O recording for post-mortem
// post-mortem analysis and offline protocol replay.
type RawRecordingConfig struct {
	Enabled      bool   `json:"enabled,omitempty"`
	Dir          string `json:"dir,omitempty"`           // default <data_dir>/recordings
	MaxBytes     int64  `json:"max_bytes,omitempty"`     // default 256 MiB
	SegmentBytes int64  `json:"segment_bytes,omitempty"` // default 16 MiB
}

// AuditConfig configures persistent authorization/config, terminal-originated,
// SQL query, and LegacyBridge interaction audit trails (separate from raw UDP recordings).
type AuditConfig struct {
	ConfigEnabled   bool   `json:"config_enabled,omitempty"`   // audit badge auth/revoke & terminal config changes
	TerminalEnabled bool   `json:"terminal_enabled,omitempty"` // audit terminal-originated swipes/timelogs/events
	SQLEnabled      bool   `json:"sql_enabled,omitempty"`      // audit SQL queries executed against TimeAccess DB
	BridgeEnabled   bool   `json:"bridge_enabled,omitempty"`   // audit LegacyBridge Helper XML (:3001), booking push (:3005), and local file parsing
	Dir             string `json:"dir,omitempty"`              // default <data_dir>/audit
	MaxBytes        int64  `json:"max_bytes,omitempty"`        // default 512 MiB (0 = unlimited)
}

const (
	// DefaultKeepaliveInterval is the default background keepalive poll interval when enabled.
	DefaultKeepaliveInterval = 2 * time.Minute
	// MinKeepaliveInterval prevents tight ping loops against physical controllers.
	MinKeepaliveInterval = 5 * time.Second
	// DefaultKeepaliveTimeout is the per-terminal ICMP/T8 probe deadline.
	DefaultKeepaliveTimeout = 3 * time.Second
)

// KeepaliveConfig configures optional periodic ICMP and/or non-destructive
// TermProto T8 keepalive pings to refresh L2/ARP state and wake idle controllers.
type KeepaliveConfig struct {
	Enabled         bool     `json:"enabled,omitempty"`
	Interval        Duration `json:"interval,omitempty"`          // default 2m
	OnlyWhenOffline *bool    `json:"only_when_offline,omitempty"` // default true (nudge silent terminals only)
	ICMP            *bool    `json:"icmp,omitempty"`              // default true (safe in all modes incl. read-only)
	T8Probe         *bool    `json:"t8_probe,omitempty"`          // default true (skipped automatically in read-only mode)
	Timeout         Duration `json:"timeout,omitempty"`           // default 3s
}

// EffectiveInterval returns the resolved keepalive tick interval.
func (k KeepaliveConfig) EffectiveInterval() time.Duration {
	if d := k.Interval.Std(); d > 0 {
		return d
	}
	return DefaultKeepaliveInterval
}

// EffectiveTimeout returns the resolved per-probe deadline.
func (k KeepaliveConfig) EffectiveTimeout() time.Duration {
	if d := k.Timeout.Std(); d > 0 {
		return d
	}
	return DefaultKeepaliveTimeout
}

// EffectiveOnlyWhenOffline reports whether keepalive skips currently online terminals (default true).
func (k KeepaliveConfig) EffectiveOnlyWhenOffline() bool {
	return k.OnlyWhenOffline == nil || *k.OnlyWhenOffline
}

// EffectiveICMP reports whether ICMP echo pings are enabled (default true).
func (k KeepaliveConfig) EffectiveICMP() bool {
	return k.ICMP == nil || *k.ICMP
}

// EffectiveT8Probe reports whether non-destructive TermProto T8 probes are enabled (default true).
func (k KeepaliveConfig) EffectiveT8Probe() bool {
	return k.T8Probe == nil || *k.T8Probe
}

// LoggingConfig configures daemon OS logging (systemd/journald or Windows Event Log)
// and optional separate RFC 5424 syslog forwarding.
type LoggingConfig struct {
	Level  string       `json:"level,omitempty"`  // debug, info, warn, error
	Format string       `json:"format,omitempty"` // json, text
	OSLog  bool         `json:"os_log,omitempty"` // enable OS native log (Windows Event Log / journald)
	Syslog SyslogConfig `json:"syslog,omitzero"`
}

// SyslogConfig configures a separate syslog destination (local Unix /dev/log or remote UDP/TCP).
type SyslogConfig struct {
	Enabled  bool   `json:"enabled,omitempty"`
	Network  string `json:"network,omitempty"`  // "udp", "tcp", or "unix" (default "udp")
	Address  string `json:"address,omitempty"`  // e.g. "127.0.0.1:514" or "/dev/log"
	Tag      string `json:"tag,omitempty"`      // default "sekid"
	Facility string `json:"facility,omitempty"` // daemon, local0..local7 (default "daemon")
}

// Location returns the configured *[time.Location] for terminal clock/DST commands,
// falling back to [time.Local] when Timezone is empty or invalid.
func (c Config) Location() *time.Location {
	if tz := strings.TrimSpace(c.Timezone); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.Local
}

// Wire encoding constants for AppPushConfig.WireEncoding.
const (
	// WireEncodingUTF16BE matches Legacy Bridge legacy TCP booking client (Encoding.BigEndianUnicode).
	WireEncodingUTF16BE = "utf16be"
	// WireEncodingASCII sends plain UTF-8/ASCII lines (for debugging or non-TimeAccess receivers).
	WireEncodingASCII = "ascii"
)

// AppPushConfig configures the outbound TCP :3005 booking push to LegacyBridge.
type AppPushConfig struct {
	Enabled         bool     `json:"enabled"`
	TargetAddr      string   `json:"target_addr"`
	ClientName      string   `json:"client_name,omitempty"` // sent in "<-c <Client> -s <Stream>>" connect handshake when non-empty
	StreamName      string   `json:"stream_name,omitempty"` // sent in "<-c <Client> -s <Stream>>" connect handshake when non-empty
	RequireACK      bool     `json:"require_ack"`
	WireEncoding    string   `json:"wire_encoding"` // "utf16be" (default, LegacyBridge) or "ascii"
	Blacklist       []string `json:"blacklist"`
	LineSeparator   string   `json:"line_separator"`
	SpoolFile       string   `json:"spool_file"`
	ReconnectDelay  Duration `json:"reconnect_delay"`
	ResponseTimeout Duration `json:"response_timeout"`
}

// TimingConfig controls TermProto UDP timers and retries.
type TimingConfig struct {
	AckTimeout        Duration `json:"ack_timeout"`
	MaxRetries        int      `json:"max_retries"`
	AliveTimeout      Duration `json:"alive_timeout"`
	ConfigPollTimeout int      `json:"config_poll_timeout_ms"`
}

// TerminalConfig describes one physical TermProto-compatible UDP terminal or controller.
type TerminalConfig struct {
	Name             string           `json:"name"`
	IP               string           `json:"ip"`
	Port             int              `json:"port"`
	GID              int              `json:"gid"`
	DID              int              `json:"did"`
	DeviceRangeStart int              `json:"device_range_start"`
	DeviceRangeEnd   int              `json:"device_range_end"`
	Model            string           `json:"model"`
	ProgramNumber    string           `json:"program_number,omitempty"` // e.g. "660-00-X-001", "666-00-X-001", "751-00-X-001"
	DSTExtended      *bool            `json:"dst_extended,omitempty"`   // nil = auto from ProgramNumber/Model ([660]=false, [666]/[751]=true)
	Color            string           `json:"color,omitempty"`          // optional UI hex colour "#rrggbb"
	BPS              int              `json:"bps"`
	Mode             int              `json:"mode"`  // ConfigData mode bitmask (default Mode7E1 = 120)
	Type             int              `json:"type"`  // ConfigData interface type (0=RS232, 1=RS485-4W, 3=RS485-2W)
	Flags            int              `json:"flags"` // ConfigData flags bitmask
	Encoding         charset.Encoding `json:"encoding"`
	Disabled         bool             `json:"disabled"`
}

// IsDSTExtended reports whether this terminal expects the 23-byte extended DST
// parameter record ("<addr> >3E01MMDD00HHMM±HHMM") rather than the 14-byte legacy
// AccessCtrl-9290 record ("<addr> >3E01MMDD00"), matching terminals.ini DSTExtendedEnabled.
func (t TerminalConfig) IsDSTExtended() bool {
	if t.DSTExtended != nil {
		return *t.DSTExtended
	}
	if strings.HasPrefix(strings.TrimSpace(t.ProgramNumber), "660") {
		return false
	}
	modelLow := strings.ToLower(t.Model)
	if (strings.Contains(modelLow, "92 90") || strings.Contains(modelLow, "9290")) && !strings.Contains(modelLow, "ac3") {
		return false
	}
	return true
}

// TerminalAddress returns the 2-byte TermProto ASCII terminal address prefix
// (byte(64+GID), byte(64+DID)), e.g. "@@" for 0/0, "A@" for 1/0, "CA" for 3/1.
func (t TerminalConfig) TerminalAddress() string {
	return formatTermProtoAddrBytes(t.GID, t.DID)
}

// TerminalID returns the 4-digit GID/DID identifier (e.g. "0000", "0100", "0301").
func (t TerminalConfig) TerminalID() string {
	return fmt.Sprintf("%02d%02d", t.GID, t.DID)
}

// Load reads and validates a JSON or YAML configuration file.
func Load(path string) (Config, error) {
	//nolint:gosec // G304: path is an operator-supplied configuration file path
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg Config
	if err := UnmarshalConfig(path, raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate config %q: %w", path, err)
	}
	return cfg, nil
}

// ApplyDefaults populates omitted optional fields with standard TermProto defaults.
func (c *Config) ApplyDefaults() {
	if c.UDPListen == "" {
		c.UDPListen = fmt.Sprintf(":%d", DefaultUDPPort)
	}
	if c.HelperListen == "" {
		c.HelperListen = "127.0.0.1:3001"
	}
	if c.DataDir == "" {
		c.DataDir = "./data"
	}
	if c.AppPush.LineSeparator == "" {
		c.AppPush.LineSeparator = "\r\n"
	}
	if c.AppPush.WireEncoding == "" {
		c.AppPush.WireEncoding = WireEncodingUTF16BE
	}
	if c.AppPush.ReconnectDelay == 0 {
		c.AppPush.ReconnectDelay = Duration(DefaultReconnectDelay)
	}
	if c.AppPush.ResponseTimeout == 0 {
		c.AppPush.ResponseTimeout = Duration(DefaultResponseTimeout)
	}
	if c.InfluxDB.Interval == 0 {
		c.InfluxDB.Interval = Duration(DefaultInfluxInterval)
	}
	if c.InfluxDB.Timeout == 0 {
		c.InfluxDB.Timeout = Duration(DefaultInfluxTimeout)
	}
	if c.Timings.AckTimeout == 0 {
		c.Timings.AckTimeout = Duration(DefaultAckTimeout)
	}
	if c.Timings.MaxRetries == 0 {
		c.Timings.MaxRetries = DefaultMaxRetries
	}
	if c.Timings.AliveTimeout == 0 {
		c.Timings.AliveTimeout = Duration(DefaultAliveTimeout)
	}
	if c.Timings.ConfigPollTimeout == 0 {
		c.Timings.ConfigPollTimeout = DefaultPollTimeoutMS
	}
	c.applyTerminalAndRuleDefaults()
}

func (c *Config) applyTerminalAndRuleDefaults() {
	for i := range c.Terminals {
		if c.Terminals[i].Port == 0 {
			c.Terminals[i].Port = DefaultUDPPort
		}
		if c.Terminals[i].Encoding == "" {
			c.Terminals[i].Encoding = charset.ISO88591
		}
		if c.Terminals[i].BPS == 0 {
			c.Terminals[i].BPS = DefaultBPS
		}
		if c.Terminals[i].Mode == 0 {
			c.Terminals[i].Mode = Mode7E1
		}
		if c.Terminals[i].DeviceRangeStart == 0 && c.Terminals[i].DeviceRangeEnd == 0 && c.Terminals[i].DID > 0 {
			c.Terminals[i].DeviceRangeStart = c.Terminals[i].DID
			c.Terminals[i].DeviceRangeEnd = c.Terminals[i].DID
		}
		c.Terminals[i].Color = strings.ToLower(strings.TrimSpace(c.Terminals[i].Color))
	}
	for i := range c.AccessRules {
		if strings.TrimSpace(c.AccessRules[i].FromHHMM) == "" {
			c.AccessRules[i].FromHHMM = DefaultRuleFrom
		}
		if strings.TrimSpace(c.AccessRules[i].ToHHMM) == "" {
			c.AccessRules[i].ToHHMM = DefaultRuleTo
		}
		if strings.TrimSpace(c.AccessRules[i].DayMask) == "" {
			c.AccessRules[i].DayMask = DayMaskAll
		}
	}
}
