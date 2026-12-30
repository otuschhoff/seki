// Package timeaccess implements an adapter for SQL TimeAccess as a composable
// Go library that can run either in-memory (embedding seki.Daemon directly with
// zero TCP :3001/:3005 or file staging) or over file + TCP network against an
// external TermProto-compatible terminal service.
package timeaccess

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess/engine"
	"github.com/otuschhoff/seki/config"
)

// TransportMode selects how the TimeAccess adapter communicates with Seki.
type TransportMode string

const (
	// ModeInMemory embeds seki.Daemon in-process: live swipes arrive via
	// seki.WithBookingSink and orders are submitted directly in memory via
	// orders.OrderRequest.Data (no :3001, :3005, or C:\Terminaldaten\ needed).
	ModeInMemory TransportMode = "inmem"

	// ModeNetwork communicates with a standalone seki (or compatible external)
	// process via staged files (SEND.REC, PARA.rec, ZUTRITT.*), UTF-16BE
	// TCP :3001 Helper XML, and a UTF-16BE TCP :3005 booking listener.
	ModeNetwork TransportMode = "network"
)

// Config configures the TimeAccess SQL bridge.
type Config struct {
	Mode TransportMode `json:"mode"` // "inmem" (default) or "network"

	// SQLDSN is the SQL Server connection string for TimeAccess
	// (e.g. "sqlserver://user:pass@sql01.corp.example.com:1433?database=TimeAccess&encrypt=true").
	SQLDSN string `json:"sql_dsn"`

	// Seki configures the embedded seki.Daemon when Mode == ModeInMemory.
	Seki *config.Config `json:"seki,omitempty"`

	// Network mode settings (used when Mode == ModeNetwork):
	HelperAddr    string   `json:"helper_addr,omitempty"`    // e.g. "192.0.2.10:3001"
	BookingListen string   `json:"booking_listen,omitempty"` // e.g. "192.0.2.10:3005"
	StagingDir    string   `json:"staging_dir,omitempty"`    // e.g. "/var/lib/seki/terminaldaten"
	ClientName    string   `json:"client_name,omitempty"`    // e.g. "EXAMPLE"
	Streams       []string `json:"streams,omitempty"`        // e.g. ["STREAM01"] (empty = auto-discover via ReadStreams)

	// Scheduling & polling intervals:
	Timezone              string          `json:"timezone,omitempty"`                 // IANA timezone for booking timestamps & sync_times (default "Europe/Berlin")
	SyncTimes             []string        `json:"sync_times"`                         // daily HH:MM list, default 04:00..19:00 every 3h
	PollFlagsInterval     config.Duration `json:"poll_flags_interval"`                // default 10s (FLAGS 5555/5556)
	BadgeQueueInterval    config.Duration `json:"badge_queue_interval"`               // default 1m (AUSWEISWARTESCHLANGE)
	OrderPollTimeout      config.Duration `json:"order_poll_timeout"`                 // default 60s
	SendDateTime          bool            `json:"send_date_time"`                     // send DateTimeWrite on sync
	SendDST               bool            `json:"send_dst"`                           // send DaylightSavingTime on sync
	WriteAuditLog         bool            `json:"write_audit_log"`                    // append <audit_file_prefix>_YYYYMMDD.dat locally
	AuditDir              string          `json:"audit_dir,omitempty"`                // directory for daily audit log & fallback spool
	AuditFilePrefix       string          `json:"audit_file_prefix,omitempty"`        // filename prefix for daily booking audit log (default "bookings")
	WideNameTerminalTypes []string        `json:"wide_name_terminal_types,omitempty"` // TEART substrings formatted with 175-char Y0 wide-name master records
	ConflictProcesses     []string        `json:"conflict_processes,omitempty"`       // local service/process name substrings refused at sekid startup
	BufferFile            string          `json:"buffer_file,omitempty"`              // durable booking catch-up spool path when SQL is down
	BufferReplayInterval  config.Duration `json:"buffer_replay_interval,omitempty"`   // default 10s

	// Layout describes the fixed-width TerminalDefinition record positions.
	Layout BookingLayout `json:"booking_layout"`

	// Engine configures modular, independently toggleable time-attendance,
	// tariff, nightly target-check, portal-workflow, digest-mailer, badge-export,
	// and sync-trigger components (all disabled by default).
	Engine engine.Config `json:"engine"`
}

// Location returns the configured *[time.Location], falling back to [time.Local] if empty/invalid.
func (c Config) Location() *time.Location {
	if tz := strings.TrimSpace(c.Timezone); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.Local
}

// DefaultConfig returns a ready-to-use configuration matching standard
// TimeAccess settings (6×/day push, 10s FLAGS poll, 1m badge queue).
func DefaultConfig(mode TransportMode) Config {
	if mode == "" {
		mode = ModeInMemory
	}
	sekiCfg := config.DefaultConfig()
	sekiCfg.AppPush.Enabled = false // direct in-memory sink (no TCP :3005 push needed)
	sekiCfg.HelperListen = ""       // disabled by default in in-memory mode
	cfg := Config{
		Mode:               mode,
		SQLDSN:             "sqlserver://svc_seki@sql01.corp.example.com:1433?database=TimeAccess&encrypt=true&authenticator=krb5&krb5-realm=CORP.EXAMPLE.COM&krb5-keytabfile=/etc/seki/svc_seki.keytab",
		HelperAddr:         "192.0.2.10:3001",
		BookingListen:      "192.0.2.10:3005",
		StagingDir:         "./terminaldaten",
		ClientName:         "EXAMPLE",
		Streams:            []string{"STREAM01"},
		Timezone:           config.DefaultTimezone,
		SyncTimes:          []string{"04:00", "07:00", "10:00", "13:00", "16:00", "19:00"},
		PollFlagsInterval:  config.Duration(defaultPollFlagsInterval),
		BadgeQueueInterval: config.Duration(defaultBadgeQueueInterval),
		OrderPollTimeout:   config.Duration(defaultOrderPollTimeout),
		SendDateTime:       true,
		SendDST:            true,
		WriteAuditLog:      true,
		AuditDir:           "./data",
		AuditFilePrefix:    DefaultAuditFilePrefix,
		Layout:             DefaultBookingLayout(),
	}
	if mode == ModeInMemory {
		cfg.Seki = &sekiCfg
	}
	return cfg
}

const (
	defaultPollFlagsInterval  = 10 * time.Second
	defaultBadgeQueueInterval = 1 * time.Minute
	defaultOrderPollTimeout   = 60 * time.Second
	// DefaultAuditFilePrefix is the default filename prefix for daily booking
	// audit logs (<prefix>_YYYYMMDD.dat). Operators needing legacy filenames
	// may override this via audit_file_prefix in bridge.yaml.
	DefaultAuditFilePrefix = "bookings"
)

// EnvSQLDSN is an optional environment variable that overrides Config.SQLDSN
// when loading configuration so database credentials do not need to be stored in JSON files.
const EnvSQLDSN = "TIMEACCESS_SQL_DSN"

// LoadConfig reads, applies defaults to, and validates a JSON or YAML Config file.
// If TIMEACCESS_SQL_DSN is set in the environment, it overrides sql_dsn from the file.
func LoadConfig(path string) (Config, error) {
	return LoadConfigWithSeki(path, nil)
}

// LoadConfigWithSeki reads, applies defaults to, and validates an TimeAccess config
// file. When mode is "inmem" and the file omits an inline `seki:` block, a copy
// of fallbackSeki (when non-nil) is injected before validation so standalone
// `bridge.yaml` files work seamlessly alongside `-c seki.yaml`.
func LoadConfigWithSeki(path string, fallbackSeki *config.Config) (Config, error) {
	//nolint:gosec // G304: path is an operator-supplied timeaccess configuration file path
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read timeaccess config %q: %w", path, err)
	}
	var cfg Config
	if err := config.UnmarshalConfig(path, raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse timeaccess config %q: %w", path, err)
	}
	if envDSN := strings.TrimSpace(os.Getenv(EnvSQLDSN)); envDSN != "" {
		cfg.SQLDSN = envDSN
	}
	cfg.ApplyDefaults()
	if cfg.Mode == ModeInMemory && cfg.Seki == nil && fallbackSeki != nil {
		sekiCopy := *fallbackSeki
		cfg.Seki = &sekiCopy
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate timeaccess config %q: %w", path, err)
	}
	return cfg, nil
}

// ApplyDefaults populates omitted fields with standard defaults.
func (c *Config) ApplyDefaults() {
	if c.Mode == "" {
		c.Mode = ModeInMemory
	}
	if c.PollFlagsInterval == 0 {
		c.PollFlagsInterval = config.Duration(defaultPollFlagsInterval)
	}
	if c.BadgeQueueInterval == 0 {
		c.BadgeQueueInterval = config.Duration(defaultBadgeQueueInterval)
	}
	if c.OrderPollTimeout == 0 {
		c.OrderPollTimeout = config.Duration(defaultOrderPollTimeout)
	}
	if c.AuditDir == "" {
		c.AuditDir = "./data"
	}
	if strings.TrimSpace(c.AuditFilePrefix) == "" {
		c.AuditFilePrefix = DefaultAuditFilePrefix
	}
	if c.ClientName == "" {
		c.ClientName = "EXAMPLE"
	}
	if strings.TrimSpace(c.Timezone) == "" {
		c.Timezone = config.DefaultTimezone
	}
	if c.Layout.TerminalPos == 0 {
		c.Layout = DefaultBookingLayout()
	}
	if strings.TrimSpace(c.Engine.Timezone) == "" {
		c.Engine.Timezone = c.Timezone
	}
	c.Engine.ApplyDefaults()
}

func (c Config) validateMode() error {
	switch c.Mode {
	case ModeInMemory:
		if c.Seki == nil {
			return errors.New("seki config is required when mode is \"inmem\"")
		}
		if err := c.Seki.Validate(); err != nil {
			return fmt.Errorf("invalid embedded seki config: %w", err)
		}
		return nil
	case ModeNetwork:
		if strings.TrimSpace(c.HelperAddr) == "" {
			return errors.New("helper_addr is required when mode is \"network\"")
		}
		if _, _, err := net.SplitHostPort(c.HelperAddr); err != nil {
			return fmt.Errorf("invalid helper_addr %q: %w", c.HelperAddr, err)
		}
		if strings.TrimSpace(c.BookingListen) != "" {
			if _, _, err := net.SplitHostPort(c.BookingListen); err != nil {
				return fmt.Errorf("invalid booking_listen %q: %w", c.BookingListen, err)
			}
		}
		if strings.TrimSpace(c.StagingDir) == "" {
			return errors.New("staging_dir is required when mode is \"network\"")
		}
		return nil
	default:
		return fmt.Errorf("invalid mode %q (want %q or %q)", c.Mode, ModeInMemory, ModeNetwork)
	}
}

// Validate checks mode-specific required settings and time formats.
func (c Config) Validate() error {
	if err := c.validateMode(); err != nil {
		return err
	}
	if tz := strings.TrimSpace(c.Timezone); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return fmt.Errorf("invalid timezone %q: %w", c.Timezone, err)
		}
	}
	for _, ts := range c.SyncTimes {
		if _, err := time.Parse(config.BackupTimeLayout, strings.TrimSpace(ts)); err != nil {
			return fmt.Errorf("invalid sync_times entry %q (want HH:MM): %w", ts, err)
		}
	}
	if c.PollFlagsInterval <= 0 {
		return errors.New("poll_flags_interval must be > 0")
	}
	if c.BadgeQueueInterval <= 0 {
		return errors.New("badge_queue_interval must be > 0")
	}
	if c.OrderPollTimeout <= 0 {
		return errors.New("order_poll_timeout must be > 0")
	}
	if c.BufferReplayInterval < 0 {
		return errors.New("buffer_replay_interval must be >= 0")
	}
	if strings.ContainsAny(c.AuditFilePrefix, "/\\\x00\r\n") || strings.Contains(c.AuditFilePrefix, "..") {
		return fmt.Errorf("invalid audit_file_prefix %q: must not contain path separators or control characters", c.AuditFilePrefix)
	}
	if err := c.Engine.Validate(); err != nil {
		return fmt.Errorf("invalid engine config: %w", err)
	}
	return nil
}
