// Package config defines the runtime configuration schema, defaults,
// validation, and optional stream*.ini stream import helpers.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/otuschhoff/seki/internal/charset"
)

// Config is the top-level configuration for seki.
type Config struct {
	ClientName   string           `json:"client_name"`
	StreamName   string           `json:"stream_name"`
	HostIP       string           `json:"host_ip"`
	UDPListen    string           `json:"udp_listen"`
	HelperListen string           `json:"helper_listen"`
	MetricsAddr  string           `json:"metrics_addr"`
	DataDir      string           `json:"data_dir"`
	StagingDir   string           `json:"staging_dir"`
	ReadOnly     bool             `json:"read_only_terminals"`
	ShutdownMode string           `json:"shutdown_operating_mode"` // "Offline" or ""
	BackupTime   string           `json:"nightly_backup_time"`     // "HH:MM" in local time, e.g. "04:00"
	AppPush      AppPushConfig    `json:"app_push"`
	Timings      TimingConfig     `json:"timings"`
	Terminals    []TerminalConfig `json:"terminals"`
}

// AppPushConfig configures the outbound TCP :3005 booking push to LegacyBridge.
type AppPushConfig struct {
	Enabled         bool     `json:"enabled"`
	TargetAddr      string   `json:"target_addr"`
	RequireACK      bool     `json:"require_ack"`
	Blacklist       []string `json:"blacklist"`
	LineSeparator   string   `json:"line_separator"`
	SpoolFile       string   `json:"spool_file"`
	ReconnectDelay  string   `json:"reconnect_delay"`
	ResponseTimeout string   `json:"response_timeout"`
}

// TimingConfig controls TermProto UDP timers and retries.
type TimingConfig struct {
	AckTimeout        string `json:"ack_timeout"`
	MaxRetries        int    `json:"max_retries"`
	AliveTimeout      string `json:"alive_timeout"`
	ConfigPollTimeout int    `json:"config_poll_timeout_ms"`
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
	BPS              int              `json:"bps"`
	Mode             int              `json:"mode"`  // ConfigData mode bitmask (default 7E1 = 8|48|64 = 120)
	Type             int              `json:"type"`  // ConfigData interface type (0=RS232, 1=RS485-4W, 3=RS485-2W)
	Flags            int              `json:"flags"` // ConfigData flags bitmask
	Encoding         charset.Encoding `json:"encoding"`
	Disabled         bool             `json:"disabled"`
}

// TermProtoAddress returns the 2-byte TermProto ASCII terminal address prefix
// (byte(64+GID), byte(64+DID)), e.g. "@@" for 0/0, "A@" for 1/0, "CA" for 3/1.
func (t TerminalConfig) TermProtoAddress() string {
	return string([]byte{byte(64 + t.GID), byte(64 + t.DID)})
}

// TerminalID returns the 4-digit GID/DID identifier (e.g. "0000", "0100", "0301").
func (t TerminalConfig) TerminalID() string {
	return fmt.Sprintf("%02d%02d", t.GID, t.DID)
}

// Load reads and validates a JSON configuration file.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate config %q: %w", path, err)
	}
	return cfg, nil
}

func (c *Config) applyDefaults() {
	if c.UDPListen == "" {
		c.UDPListen = ":30464"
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
	if c.AppPush.ReconnectDelay == "" {
		c.AppPush.ReconnectDelay = "5s"
	}
	if c.AppPush.ResponseTimeout == "" {
		c.AppPush.ResponseTimeout = "10s"
	}
	if c.Timings.AckTimeout == "" {
		c.Timings.AckTimeout = "3s"
	}
	if c.Timings.MaxRetries <= 0 {
		c.Timings.MaxRetries = 3
	}
	if c.Timings.AliveTimeout == "" {
		c.Timings.AliveTimeout = "60s"
	}
	if c.Timings.ConfigPollTimeout <= 0 {
		c.Timings.ConfigPollTimeout = 500
	}
	for i := range c.Terminals {
		if c.Terminals[i].Port == 0 {
			c.Terminals[i].Port = 30464
		}
		if c.Terminals[i].Encoding == "" {
			c.Terminals[i].Encoding = charset.ISO88591
		}
		if c.Terminals[i].BPS == 0 {
			c.Terminals[i].BPS = 9600
		}
		if c.Terminals[i].Mode == 0 {
			c.Terminals[i].Mode = 120 // 7E1
		}
	}
}

// Validate checks required fields, IP addresses, durations, and terminal uniqueness.
func (c Config) Validate() error {
	if strings.TrimSpace(c.ClientName) == "" {
		return errors.New("client_name is required")
	}
	if strings.TrimSpace(c.StreamName) == "" {
		return errors.New("stream_name is required")
	}
	if c.HostIP != "" {
		if _, err := netip.ParseAddr(c.HostIP); err != nil {
			return fmt.Errorf("invalid host_ip %q: %w", c.HostIP, err)
		}
	}
	if _, err := c.AckTimeoutDuration(); err != nil {
		return fmt.Errorf("invalid timings.ack_timeout: %w", err)
	}
	if _, err := c.AliveTimeoutDuration(); err != nil {
		return fmt.Errorf("invalid timings.alive_timeout: %w", err)
	}
	if _, err := c.ReconnectDelayDuration(); err != nil {
		return fmt.Errorf("invalid app_push.reconnect_delay: %w", err)
	}
	if _, err := c.ResponseTimeoutDuration(); err != nil {
		return fmt.Errorf("invalid app_push.response_timeout: %w", err)
	}
	if c.BackupTime != "" {
		if _, err := time.Parse("15:04", c.BackupTime); err != nil {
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
		if t.GID < 0 || t.GID > 63 || t.DID < 0 || t.DID > 63 {
			return fmt.Errorf("terminal[%d] (%s) GID/DID out of TermProto range 0..63: %d/%d", i, t.Name, t.GID, t.DID)
		}
		addr := t.TermProtoAddress()
		if _, dup := seenAddr[addr]; dup {
			return fmt.Errorf("duplicate TermProto address %q (GID=%d DID=%d)", addr, t.GID, t.DID)
		}
		seenAddr[addr] = struct{}{}
		if _, dup := seenIP[t.IP]; dup {
			return fmt.Errorf("duplicate terminal IP %q", t.IP)
		}
		seenIP[t.IP] = struct{}{}
	}
	return nil
}

// AckTimeoutDuration parses timings.ack_timeout.
func (c Config) AckTimeoutDuration() (time.Duration, error) {
	return time.ParseDuration(c.Timings.AckTimeout)
}

// AliveTimeoutDuration parses timings.alive_timeout.
func (c Config) AliveTimeoutDuration() (time.Duration, error) {
	return time.ParseDuration(c.Timings.AliveTimeout)
}

// ReconnectDelayDuration parses app_push.reconnect_delay.
func (c Config) ReconnectDelayDuration() (time.Duration, error) {
	return time.ParseDuration(c.AppPush.ReconnectDelay)
}

// ResponseTimeoutDuration parses app_push.response_timeout.
func (c Config) ResponseTimeoutDuration() (time.Duration, error) {
	return time.ParseDuration(c.AppPush.ResponseTimeout)
}
