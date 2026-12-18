// Package config defines the runtime configuration schema, defaults,
// validation, and optional stream*.ini stream import helpers.
package config

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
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

// DefaultConfig returns a ready-to-use configuration matching the
// sample TermProto terminals.
func DefaultConfig() Config {
	return Config{
		ClientName:   "EXAMPLE",
		StreamName:   "STREAM01",
		HostIP:       "192.0.2.10",
		UDPListen:    ":30464",
		HelperListen: "127.0.0.1:3001",
		MetricsAddr:  "127.0.0.1:9100",
		DataDir:      "./data",
		StagingDir:   `C:\Terminaldaten`,
		ReadOnly:     false,
		ShutdownMode: "Offline",
		BackupTime:   "04:00",
		AppPush: AppPushConfig{
			Enabled:         true,
			TargetAddr:      "192.0.2.10:3005",
			RequireACK:      true,
			Blacklist:       []string{"X", "S", "s", "O", ">", "Y", "G", "i", "f"},
			LineSeparator:   "\r\n",
			SpoolFile:       "stream01.booking",
			ReconnectDelay:  "5s",
			ResponseTimeout: "10s",
		},
		Timings: TimingConfig{
			AckTimeout:        "3s",
			MaxRetries:        3,
			AliveTimeout:      "60s",
			ConfigPollTimeout: 500,
		},
		Terminals: []TerminalConfig{
			{Name: "SiteA-AC-0000", IP: "192.0.2.101", Port: 30464, GID: 0, DID: 0, DeviceRangeStart: 0, DeviceRangeEnd: 8, Model: "AccessCtrl-9290", BPS: 9600, Mode: 120, Type: 3, Flags: 16, Encoding: charset.ISO88591},
			{Name: "SiteA-AC-0100", IP: "192.0.2.102", Port: 30464, GID: 1, DID: 0, DeviceRangeStart: 0, DeviceRangeEnd: 16, Model: "AccessCtrl-AC3", BPS: 9600, Mode: 120, Type: 3, Flags: 16, Encoding: charset.ISO88591},
			{Name: "SiteB-Term-0301", IP: "198.51.100.11", Port: 30464, GID: 3, DID: 1, DeviceRangeStart: 1, DeviceRangeEnd: 1, Model: "TermProto Terminal Type-B", BPS: 9600, Mode: 120, Type: 0, Flags: 0, Encoding: charset.ISO88591},
			{Name: "SiteB-Term-0302", IP: "198.51.100.12", Port: 30464, GID: 3, DID: 2, DeviceRangeStart: 2, DeviceRangeEnd: 2, Model: "TermProto Terminal Type-B", BPS: 9600, Mode: 120, Type: 0, Flags: 0, Encoding: charset.ISO88591},
			{Name: "SiteB-Term-0303", IP: "198.51.100.13", Port: 30464, GID: 3, DID: 3, DeviceRangeStart: 3, DeviceRangeEnd: 3, Model: "TermProto Terminal Type-B", BPS: 9600, Mode: 120, Type: 0, Flags: 0, Encoding: charset.ISO88591},
		},
	}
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

// ImportStreamINI parses a stream*.ini stream configuration file (ignoring any FTPPassword fields)
// and produces a clean Config struct.
func ImportStreamINI(path, clientName, streamName string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open ini %q: %w", path, err)
	}
	defer f.Close()

	cfg := DefaultConfig()
	cfg.ClientName = clientName
	cfg.StreamName = streamName
	cfg.Terminals = nil

	sections := make(map[string]map[string]string)
	curSec := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			curSec = strings.TrimSpace(line[1 : len(line)-1])
			if sections[curSec] == nil {
				sections[curSec] = make(map[string]string)
			}
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && curSec != "" {
			key := strings.TrimSpace(k)
			if strings.Contains(strings.ToLower(key), "password") {
				continue // never import plaintext FTP passwords
			}
			sections[curSec][key] = strings.TrimSpace(v)
		}
	}
	if err := sc.Err(); err != nil {
		return Config{}, fmt.Errorf("scan ini %q: %w", path, err)
	}

	for sec, kv := range sections {
		if hip := kv["HostIPAddress"]; hip != "" {
			cfg.HostIP = hip
		}
		if bl := kv["Blacklist"]; bl != "" {
			var list []string
			for _, tok := range strings.Split(bl, ";") {
				if tok = strings.TrimSpace(tok); tok != "" {
					list = append(list, tok)
				}
			}
			cfg.AppPush.Blacklist = list
		}
		if ip := kv["IPAddress"]; ip != "" && kv["GID"] != "" {
			gid, _ := strconv.Atoi(kv["GID"])
			did, _ := strconv.Atoi(kv["DID"])
			port, _ := strconv.Atoi(kv["Port"])
			if port == 0 {
				port = 30464
			}
			cfg.Terminals = append(cfg.Terminals, TerminalConfig{
				Name:             sec,
				IP:               ip,
				Port:             port,
				GID:              gid,
				DID:              did,
				DeviceRangeStart: did,
				DeviceRangeEnd:   did,
				Model:            kv["Type"],
				Encoding:         charset.ISO88591,
				Disabled:         strings.EqualFold(kv["TemporarilyDisabled"], "Y"),
			})
		}
	}
	cfg.applyDefaults()
	return cfg, nil
}
