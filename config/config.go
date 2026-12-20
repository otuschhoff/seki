// Package config defines the runtime configuration schema, defaults,
// validation, and optional stream*.ini stream import helpers.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/otuschhoff/seki/charset"
)

// TermProto protocol and serial-adapter configuration constants (56-byte ConfigData block).
const (
	TermProtoAddrBase  = '@' // ASCII 64; 2-byte address is (64+GID, 64+DID)
	MaxTermProtoID     = 63
	BackupTimeLayout = "15:04"

	DefaultUDPPort         = 30464
	DefaultBPS             = 9600
	DefaultPollTimeoutMS   = 500
	DefaultOrdersFileName  = "orders.json"
	DefaultRecordingsDir   = "recordings"
	DefaultAuditDir        = "audit"
	DefaultTimezone        = "Europe/Berlin"
	ShutdownModeOnline     = "Online"
	ShutdownModeOffline    = "Offline"
	ShutdownModeAutonomous = "Autonomous"

	ModeDataBits7  = 8
	ModeDataBits8  = 12
	ModeParityNone = 0
	ModeParityOdd  = 16
	ModeParityEven = 48
	ModeStopBits1  = 64
	ModeStopBits2  = 192
	Mode7E1        = ModeDataBits7 | ModeParityEven | ModeStopBits1 // 120

	TypeRS232         = 0
	TypeRS485FourWire = 1
	TypeRS485TwoWire  = 3

	FlagIgnoreURecord  = 2
	FlagContentionMode = 4
	FlagDisableStatus  = 8
	FlagSubtermSupport = 16
)

// Duration is a time.Duration that marshals/unmarshals as a Go duration string (e.g. "3s").
type Duration time.Duration

// MarshalJSON encodes Duration as a quoted Go duration string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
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

// Std returns the underlying time.Duration.
func (d Duration) Std() time.Duration {
	return time.Duration(d)
}

// Config is the top-level configuration for seki.
type Config struct {
	ClientName    string              `json:"client_name"`
	StreamName    string              `json:"stream_name"`
	HostIP        string              `json:"host_ip"`
	Timezone      string              `json:"timezone,omitempty"` // IANA timezone for U1/DST terminal records (e.g. "Europe/Berlin"; empty = time.Local)
	UDPListen     string              `json:"udp_listen"`
	HelperListen  string              `json:"helper_listen"`
	ControlSocket string              `json:"control_socket,omitempty"` // Unix socket path (Linux/macOS) or Windows named pipe (e.g. `\\.\pipe\sekid`)
	DataDir       string              `json:"data_dir"`
	StagingDir    string              `json:"staging_dir"`
	ReadOnly      bool                `json:"read_only_terminals"`
	ShutdownMode  string              `json:"shutdown_operating_mode"` // "Offline" (" T1"), "Online" (" T0"), "Autonomous" (" T2"), or ""
	BackupTime    string              `json:"nightly_backup_time"`     // "HH:MM" in Timezone, e.g. "04:00"
	Logging       LoggingConfig       `json:"logging,omitempty"`
	InfluxDB      InfluxDBConfig      `json:"influxdb,omitempty"`
	Recording     RawRecordingConfig  `json:"recording,omitempty"`
	Audit         AuditConfig         `json:"audit,omitempty"`
	AppPush       AppPushConfig       `json:"app_push"`
	Timings       TimingConfig        `json:"timings"`
	Terminals     []TerminalConfig    `json:"terminals"`
	Doors         []DoorConfig        `json:"doors,omitempty"`
	AccessGroups  []AccessGroupConfig `json:"access_groups,omitempty"`
	AccessRules   []AccessRuleConfig  `json:"access_rules,omitempty"`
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

// AuditConfig configures persistent authorization/config and terminal-originated
// event audit trails (separate from raw UDP recordings).
type AuditConfig struct {
	ConfigEnabled   bool   `json:"config_enabled,omitempty"`   // audit badge auth/revoke & terminal config changes
	TerminalEnabled bool   `json:"terminal_enabled,omitempty"` // audit terminal-originated swipes/timelogs/events
	Dir             string `json:"dir,omitempty"`              // default <data_dir>/audit
	MaxBytes        int64  `json:"max_bytes,omitempty"`        // default 512 MiB (0 = unlimited)
}

// LoggingConfig configures daemon OS logging (systemd/journald or Windows Event Log)
// and optional separate RFC 5424 syslog forwarding.
type LoggingConfig struct {
	Level  string       `json:"level,omitempty"`  // debug, info, warn, error
	Format string       `json:"format,omitempty"` // json, text
	OSLog  bool         `json:"os_log,omitempty"` // enable OS native log (Windows Event Log / journald)
	Syslog SyslogConfig `json:"syslog,omitempty"`
}

// SyslogConfig configures a separate syslog destination (local Unix /dev/log or remote UDP/TCP).
type SyslogConfig struct {
	Enabled  bool   `json:"enabled,omitempty"`
	Network  string `json:"network,omitempty"`  // "udp", "tcp", or "unix" (default "udp")
	Address  string `json:"address,omitempty"`  // e.g. "127.0.0.1:514" or "/dev/log"
	Tag      string `json:"tag,omitempty"`      // default "sekid"
	Facility string `json:"facility,omitempty"` // daemon, local0..local7 (default "daemon")
}

// Location returns the configured *time.Location for terminal clock/DST commands,
// falling back to time.Local when Timezone is empty or invalid.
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
	// WireEncodingUTF16BE matches TimeAccess LegacyBridge legacy-booking-client (Encoding.BigEndianUnicode).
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
	if strings.Contains(strings.ToLower(t.Model), "AccessCtrl-9290") {
		return false
	}
	return true
}

// TermProtoAddress returns the 2-byte TermProto ASCII terminal address prefix
// (byte(64+GID), byte(64+DID)), e.g. "@@" for 0/0, "A@" for 1/0, "CA" for 3/1.
func (t TerminalConfig) TermProtoAddress() string {
	return string([]byte{byte(TermProtoAddrBase + t.GID), byte(TermProtoAddrBase + t.DID)})
}

// TerminalID returns the 4-digit GID/DID identifier (e.g. "0000", "0100", "0301").
func (t TerminalConfig) TerminalID() string {
	return fmt.Sprintf("%02d%02d", t.GID, t.DID)
}

// DoorConfig describes an explicit door/reader definition or override in seki config.
// When its GID/DID matches a SQL dbo.TERMINALS row, non-empty/non-nil fields override
// the SQL metadata; otherwise it defines a config-managed door mapped to its controller.
type DoorConfig struct {
	Name          string `json:"name,omitempty"`
	GID           int    `json:"gid"`
	DID           int    `json:"did"`
	Controller    string `json:"controller,omitempty"` // optional controller terminal ID, address, name, or IP
	Type          string `json:"type,omitempty"`
	AccessEnabled *bool  `json:"access_enabled,omitempty"`
	Disabled      bool   `json:"disabled,omitempty"`
}

// TermProtoAddress returns the 2-byte TermProto ASCII address for this door.
func (d DoorConfig) TermProtoAddress() string {
	return string([]byte{byte(TermProtoAddrBase + d.GID), byte(TermProtoAddrBase + d.DID)})
}

// DoorID returns the 4-digit GID/DID identifier (e.g. "0001", "0102").
func (d DoorConfig) DoorID() string {
	return fmt.Sprintf("%02d%02d", d.GID, d.DID)
}

// AccessGroupConfig describes a config-managed TimeAccess access group definition or override.
type AccessGroupConfig struct {
	ID       int    `json:"id"`                 // TimeAccess ZGLNR (> 0)
	Code     string `json:"code,omitempty"`     // TermProto ZGBEZGR
	Name     string `json:"name,omitempty"`     // Human-readable group name
	Disabled *bool  `json:"disabled,omitempty"` // nil = inherit SQL state; true = disabled; false = enabled
}

// AccessRuleConfig describes a config-managed door access rule for an TimeAccess access group.
type AccessRuleConfig struct {
	ID        string `json:"id,omitempty"`         // stable rule identifier (auto-generated if empty)
	GroupID   int    `json:"group_id"`             // TimeAccess ZGLNR
	Door      string `json:"door"`                 // Door ID ("0103"), TermProto addr ("AC"), TEINDEX, or "*" for all doors
	FromHHMM  string `json:"from"`                 // "HH:MM" (default "00:00")
	ToHHMM    string `json:"to"`                   // "HH:MM" (default "23:59")
	DayMask   string `json:"day_mask"`             // 7-char Mon..Sun '0'/'1' (default "1111111")
	ValidFrom string `json:"valid_from,omitempty"` // "YYYY-MM-DD"
	Disabled  bool   `json:"disabled,omitempty"`
}

// EffectiveID returns the rule's explicit ID or a deterministic fallback.
func (r AccessRuleConfig) EffectiveID() string {
	if id := strings.TrimSpace(r.ID); id != "" {
		return id
	}
	return fmt.Sprintf("cfg-%d-%s", r.GroupID, strings.TrimSpace(r.Door))
}

// ParseDayMask parses either a 7-character '0'/'1' Mon..Sun bitmask or a
// human-friendly day specification ("Mon-Sun", "Mon-Fri", "Sat-Sun", "Mon,Wed,Fri", "None", "all").
func ParseDayMask(spec string) (string, error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return "1111111", nil
	}
	if len(s) == 7 {
		isMask := true
		for i := 0; i < 7; i++ {
			if s[i] != '0' && s[i] != '1' {
				isMask = false
				break
			}
		}
		if isMask {
			return s, nil
		}
	}
	switch strings.ToLower(s) {
	case "all", "mon-sun", "daily", "everyday":
		return "1111111", nil
	case "weekdays", "mon-fri":
		return "1111100", nil
	case "mon-sat":
		return "1111110", nil
	case "weekend", "sat-sun":
		return "0000011", nil
	case "none", "off":
		return "0000000", nil
	}
	dayIndex := map[string]int{
		"mon": 0, "monday": 0, "mo": 0,
		"tue": 1, "tuesday": 1, "di": 1,
		"wed": 2, "wednesday": 2, "mi": 2,
		"thu": 3, "thursday": 3, "do": 3,
		"fri": 4, "friday": 4, "fr": 4,
		"sat": 5, "saturday": 5, "sa": 5,
		"sun": 6, "sunday": 6, "so": 6,
	}
	bits := []byte("0000000")
	for _, part := range strings.Split(s, ",") {
		p := strings.TrimSpace(strings.ToLower(part))
		if p == "" {
			continue
		}
		if a, b, ok := strings.Cut(p, "-"); ok {
			start, ok1 := dayIndex[strings.TrimSpace(a)]
			end, ok2 := dayIndex[strings.TrimSpace(b)]
			if !ok1 || !ok2 || start > end {
				return "", fmt.Errorf("invalid day range %q", part)
			}
			for i := start; i <= end; i++ {
				bits[i] = '1'
			}
			continue
		}
		idx, ok := dayIndex[p]
		if !ok {
			return "", fmt.Errorf("invalid day %q (want Mon-Sun, Mon-Fri, Mon,Wed,Fri, None, or 7-bit mask)", part)
		}
		bits[idx] = '1'
	}
	return string(bits), nil
}

// Load reads and validates a JSON or YAML configuration file.
func Load(path string) (Config, error) {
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
		c.AppPush.ReconnectDelay = Duration(5 * time.Second)
	}
	if c.AppPush.ResponseTimeout == 0 {
		c.AppPush.ResponseTimeout = Duration(10 * time.Second)
	}
	if c.InfluxDB.Interval == 0 {
		c.InfluxDB.Interval = Duration(30 * time.Second)
	}
	if c.InfluxDB.Timeout == 0 {
		c.InfluxDB.Timeout = Duration(10 * time.Second)
	}
	if c.Timings.AckTimeout == 0 {
		c.Timings.AckTimeout = Duration(3 * time.Second)
	}
	if c.Timings.MaxRetries == 0 {
		c.Timings.MaxRetries = 3
	}
	if c.Timings.AliveTimeout == 0 {
		c.Timings.AliveTimeout = Duration(60 * time.Second)
	}
	if c.Timings.ConfigPollTimeout == 0 {
		c.Timings.ConfigPollTimeout = DefaultPollTimeoutMS
	}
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
	}
	for i := range c.AccessRules {
		if strings.TrimSpace(c.AccessRules[i].FromHHMM) == "" {
			c.AccessRules[i].FromHHMM = "00:00"
		}
		if strings.TrimSpace(c.AccessRules[i].ToHHMM) == "" {
			c.AccessRules[i].ToHHMM = "23:59"
		}
		if strings.TrimSpace(c.AccessRules[i].DayMask) == "" {
			c.AccessRules[i].DayMask = "1111111"
		}
	}
}

// Validate checks required fields, IP addresses, durations, numeric bounds, and terminal uniqueness.
func (c Config) Validate() error {
	if strings.TrimSpace(c.ClientName) == "" {
		return errors.New("client_name is required")
	}
	if strings.TrimSpace(c.StreamName) == "" {
		return errors.New("stream_name is required")
	}
	if c.HostIP != "" {
		addr, err := netip.ParseAddr(c.HostIP)
		if err != nil || !addr.Is4() {
			return fmt.Errorf("invalid host_ip %q (must be IPv4)", c.HostIP)
		}
	}
	for name, addr := range map[string]string{
		"udp_listen":    c.UDPListen,
		"helper_listen": c.HelperListen,
	} {
		if addr != "" {
			if _, _, err := net.SplitHostPort(addr); err != nil {
				return fmt.Errorf("invalid %s %q: %w", name, addr, err)
			}
		}
	}
	if c.InfluxDB.Enabled {
		if strings.TrimSpace(c.InfluxDB.URL) == "" {
			return errors.New("influxdb.url is required when influxdb is enabled")
		}
		if strings.TrimSpace(c.InfluxDB.Org) == "" || strings.TrimSpace(c.InfluxDB.Bucket) == "" {
			return errors.New("influxdb.org and influxdb.bucket are required when influxdb is enabled")
		}
		if c.InfluxDB.Interval < 0 {
			return errors.New("influxdb.interval must be >= 0")
		}
		if c.InfluxDB.Timeout < 0 {
			return errors.New("influxdb.timeout must be >= 0")
		}
	}
	if c.AppPush.Enabled && c.AppPush.TargetAddr != "" {
		if _, _, err := net.SplitHostPort(c.AppPush.TargetAddr); err != nil {
			return fmt.Errorf("invalid app_push.target_addr %q: %w", c.AppPush.TargetAddr, err)
		}
	}
	switch strings.ToLower(strings.TrimSpace(c.AppPush.WireEncoding)) {
	case "", WireEncodingUTF16BE, WireEncodingASCII:
	default:
		return fmt.Errorf("invalid app_push.wire_encoding %q (want %q or %q)", c.AppPush.WireEncoding, WireEncodingUTF16BE, WireEncodingASCII)
	}
	if tz := strings.TrimSpace(c.Timezone); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return fmt.Errorf("invalid timezone %q: %w", c.Timezone, err)
		}
	}
	switch strings.ToLower(strings.TrimSpace(c.ShutdownMode)) {
	case "", "offline", "online", "autonomous":
	default:
		return fmt.Errorf("invalid shutdown_operating_mode %q (want Offline, Online, Autonomous, or empty)", c.ShutdownMode)
	}
	if c.Timings.AckTimeout <= 0 {
		return errors.New("timings.ack_timeout must be > 0")
	}
	if c.Timings.AliveTimeout <= 0 {
		return errors.New("timings.alive_timeout must be > 0")
	}
	if c.Timings.MaxRetries < 0 {
		return errors.New("timings.max_retries must be >= 0")
	}
	if c.Timings.ConfigPollTimeout < 0 || c.Timings.ConfigPollTimeout > math.MaxUint32 {
		return errors.New("timings.config_poll_timeout_ms out of range")
	}
	if c.AppPush.ReconnectDelay <= 0 {
		return errors.New("app_push.reconnect_delay must be > 0")
	}
	if c.AppPush.ResponseTimeout <= 0 {
		return errors.New("app_push.response_timeout must be > 0")
	}
	if c.BackupTime != "" {
		if _, err := time.Parse(BackupTimeLayout, c.BackupTime); err != nil {
			return fmt.Errorf("invalid nightly_backup_time %q (want HH:MM): %w", c.BackupTime, err)
		}
	}
	seenAddr := make(map[string]struct{}, len(c.Terminals))
	seenIP := make(map[string]struct{}, len(c.Terminals))
	for i, t := range c.Terminals {
		if t.Disabled {
			continue
		}
		if _, err := netip.ParseAddr(t.IP); err != nil {
			return fmt.Errorf("terminal[%d] (%s) invalid ip %q: %w", i, t.Name, t.IP, err)
		}
		if t.Port < 0 || t.Port > math.MaxUint16 {
			return fmt.Errorf("terminal[%d] (%s) port %d out of range 0..65535", i, t.Name, t.Port)
		}
		if t.GID < 0 || t.GID > MaxTermProtoID || t.DID < 0 || t.DID > MaxTermProtoID {
			return fmt.Errorf("terminal[%d] (%s) GID/DID out of TermProto range 0..%d: %d/%d", i, t.Name, MaxTermProtoID, t.GID, t.DID)
		}
		if t.DeviceRangeStart < 0 || t.DeviceRangeEnd < 0 || t.DeviceRangeStart > MaxTermProtoID || t.DeviceRangeEnd > MaxTermProtoID || t.DeviceRangeStart > t.DeviceRangeEnd {
			return fmt.Errorf("terminal[%d] (%s) invalid device_range %d..%d (want 0..%d with start <= end)", i, t.Name, t.DeviceRangeStart, t.DeviceRangeEnd, MaxTermProtoID)
		}
		if t.BPS < 0 || t.Mode < 0 || t.Type < 0 || t.Flags < 0 {
			return fmt.Errorf("terminal[%d] (%s) serial/config values must be >= 0", i, t.Name)
		}
		if _, dup := seenIP[t.IP]; dup {
			return fmt.Errorf("duplicate terminal IP %q", t.IP)
		}
		seenIP[t.IP] = struct{}{}

		primaryAddr := t.TermProtoAddress()
		if _, dup := seenAddr[primaryAddr]; dup {
			return fmt.Errorf("duplicate TermProto address %q (GID=%d DID=%d)", primaryAddr, t.GID, t.DID)
		}
		seenAddr[primaryAddr] = struct{}{}
		for did := t.DeviceRangeStart; did <= t.DeviceRangeEnd; did++ {
			subAddr := string([]byte{byte(TermProtoAddrBase + t.GID), byte(TermProtoAddrBase + did)})
			if subAddr == primaryAddr {
				continue
			}
			if _, dup := seenAddr[subAddr]; dup {
				return fmt.Errorf("overlapping sub-terminal TermProto address %q (GID=%d DID=%d)", subAddr, t.GID, did)
			}
			seenAddr[subAddr] = struct{}{}
		}
	}
	seenDoorAddr := make(map[string]struct{}, len(c.Doors))
	for i, d := range c.Doors {
		if d.GID < 0 || d.GID > MaxTermProtoID || d.DID < 0 || d.DID > MaxTermProtoID {
			return fmt.Errorf("door[%d] (%s) GID/DID out of TermProto range 0..%d: %d/%d", i, d.Name, MaxTermProtoID, d.GID, d.DID)
		}
		addr := d.TermProtoAddress()
		if _, dup := seenDoorAddr[addr]; dup {
			return fmt.Errorf("duplicate door TermProto address %q (GID=%d DID=%d)", addr, d.GID, d.DID)
		}
		seenDoorAddr[addr] = struct{}{}
	}
	seenGroupID := make(map[int]struct{}, len(c.AccessGroups))
	for i, g := range c.AccessGroups {
		if g.ID <= 0 {
			return fmt.Errorf("access_group[%d] (%s) id must be > 0", i, g.Name)
		}
		if _, dup := seenGroupID[g.ID]; dup {
			return fmt.Errorf("duplicate access_group id %d", g.ID)
		}
		seenGroupID[g.ID] = struct{}{}
	}
	seenRuleID := make(map[string]struct{}, len(c.AccessRules))
	for i, r := range c.AccessRules {
		if r.GroupID <= 0 {
			return fmt.Errorf("access_rule[%d] group_id must be > 0", i)
		}
		if strings.TrimSpace(r.Door) == "" {
			return fmt.Errorf("access_rule[%d] door is required", i)
		}
		if _, err := time.Parse(BackupTimeLayout, r.FromHHMM); err != nil {
			return fmt.Errorf("access_rule[%d] invalid from %q (want HH:MM): %w", i, r.FromHHMM, err)
		}
		if _, err := time.Parse(BackupTimeLayout, r.ToHHMM); err != nil {
			return fmt.Errorf("access_rule[%d] invalid to %q (want HH:MM): %w", i, r.ToHHMM, err)
		}
		if len(r.DayMask) != 7 {
			return fmt.Errorf("access_rule[%d] invalid day_mask %q (want 7 chars of 0/1)", i, r.DayMask)
		}
		for j := 0; j < 7; j++ {
			if r.DayMask[j] != '0' && r.DayMask[j] != '1' {
				return fmt.Errorf("access_rule[%d] invalid day_mask %q (want 7 chars of 0/1)", i, r.DayMask)
			}
		}
		if vf := strings.TrimSpace(r.ValidFrom); vf != "" {
			if _, err := time.Parse("2006-01-02", vf); err != nil {
				return fmt.Errorf("access_rule[%d] invalid valid_from %q (want YYYY-MM-DD): %w", i, vf, err)
			}
		}
		id := r.EffectiveID()
		if _, dup := seenRuleID[id]; dup {
			return fmt.Errorf("duplicate access_rule id %q", id)
		}
		seenRuleID[id] = struct{}{}
	}
	return nil
}
