package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strings"
	"time"
)

// Validate checks required fields, IP addresses, durations, numeric bounds, and uniqueness.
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
	listenAddrs := [2]struct{ name, addr string }{
		{"udp_listen", c.UDPListen},
		{"helper_listen", c.HelperListen},
	}
	for _, la := range listenAddrs {
		if la.addr != "" {
			if _, _, err := net.SplitHostPort(la.addr); err != nil {
				return fmt.Errorf("invalid %s %q: %w", la.name, la.addr, err)
			}
		}
	}
	if strings.TrimSpace(c.TerminalMode) != "" {
		if _, err := NormalizeTerminalMode(c.TerminalMode); err != nil {
			return err
		}
	}
	if err := c.validateIntegrations(); err != nil {
		return err
	}
	if err := c.validateTimingsAndSchedule(); err != nil {
		return err
	}
	if err := c.validateTerminals(); err != nil {
		return err
	}
	return c.validateAccessEntries()
}

func (c Config) validateInfluxDB() error {
	if !c.InfluxDB.Enabled {
		return nil
	}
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
	return nil
}

func (c Config) validateKeepalive() error {
	if c.Keepalive.Interval < 0 {
		return errors.New("keepalive.interval must be >= 0")
	}
	if c.Keepalive.Timeout < 0 {
		return errors.New("keepalive.timeout must be >= 0")
	}
	if !c.Keepalive.Enabled {
		return nil
	}
	if c.Keepalive.EffectiveInterval() < MinKeepaliveInterval {
		return fmt.Errorf("keepalive.interval must be >= %s", MinKeepaliveInterval)
	}
	if !c.Keepalive.EffectiveICMP() && !c.Keepalive.EffectiveT8Probe() {
		return errors.New("keepalive requires at least one of icmp or t8_probe to be true")
	}
	return nil
}

func (c Config) validateIntegrations() error {
	for _, rawIP := range c.HelperAllowedIPs {
		if _, err := netip.ParseAddr(strings.TrimSpace(rawIP)); err != nil {
			return fmt.Errorf("invalid helper_allowed_ips entry %q: %w", rawIP, err)
		}
	}
	if err := c.validateInfluxDB(); err != nil {
		return err
	}
	if err := c.validateKeepalive(); err != nil {
		return err
	}
	if c.AppPush.Enabled && c.AppPush.TargetAddr != "" {
		if _, _, err := net.SplitHostPort(c.AppPush.TargetAddr); err != nil {
			return fmt.Errorf("invalid app_push.target_addr %q: %w", c.AppPush.TargetAddr, err)
		}
	}
	switch strings.ToLower(strings.TrimSpace(c.AppPush.WireEncoding)) {
	case "", WireEncodingUTF16BE, WireEncodingASCII:
		return nil
	default:
		return fmt.Errorf("invalid app_push.wire_encoding %q (want %q or %q)", c.AppPush.WireEncoding, WireEncodingUTF16BE, WireEncodingASCII)
	}
}

func (c Config) validateTimingsAndSchedule() error {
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
	return nil
}

// IsValidHexColor reports whether s is a 6-digit CSS hex colour ("#RRGGBB").
func IsValidHexColor(s string) bool {
	const hexColorLen = 7
	if len(s) != hexColorLen || s[0] != '#' {
		return false
	}
	for i := 1; i < hexColorLen; i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func (c Config) validateTerminals() error {
	seenAddr := make(map[string]struct{}, len(c.Terminals))
	seenIP := make(map[netip.Addr]struct{}, len(c.Terminals))
	for i, t := range c.Terminals {
		if color := strings.TrimSpace(t.Color); color != "" && !IsValidHexColor(color) {
			return fmt.Errorf("terminal[%d] (%s) invalid color %q (want #RRGGBB)", i, t.Name, t.Color)
		}
		if t.Disabled {
			continue
		}
		if err := validateOneTerminal(i, t, seenIP, seenAddr); err != nil {
			return err
		}
	}
	return nil
}

func validateOneTerminal(i int, t TerminalConfig, seenIP map[netip.Addr]struct{}, seenAddr map[string]struct{}) error {
	parsedIP, err := netip.ParseAddr(t.IP)
	if err != nil {
		return fmt.Errorf("terminal[%d] (%s) invalid ip %q: %w", i, t.Name, t.IP, err)
	}
	canonIP := parsedIP.Unmap()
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
	if _, dup := seenIP[canonIP]; dup {
		return fmt.Errorf("duplicate terminal IP %q", t.IP)
	}
	seenIP[canonIP] = struct{}{}

	primaryAddr := t.TerminalAddress()
	if _, dup := seenAddr[primaryAddr]; dup {
		return fmt.Errorf("duplicate TermProto address %q (GID=%d DID=%d)", primaryAddr, t.GID, t.DID)
	}
	seenAddr[primaryAddr] = struct{}{}
	for did := t.DeviceRangeStart; did <= t.DeviceRangeEnd; did++ {
		subAddr := formatTermProtoAddrBytes(t.GID, did)
		if subAddr == primaryAddr {
			continue
		}
		if _, dup := seenAddr[subAddr]; dup {
			return fmt.Errorf("overlapping sub-terminal TermProto address %q (GID=%d DID=%d)", subAddr, t.GID, did)
		}
		seenAddr[subAddr] = struct{}{}
	}
	return nil
}

func (c Config) validateAccessEntries() error {
	seenDoorAddr := make(map[string]struct{}, len(c.Doors))
	for i, d := range c.Doors {
		if d.GID < 0 || d.GID > MaxTermProtoID || d.DID < 0 || d.DID > MaxTermProtoID {
			return fmt.Errorf("door[%d] (%s) GID/DID out of TermProto range 0..%d: %d/%d", i, d.Name, MaxTermProtoID, d.GID, d.DID)
		}
		addr := d.TerminalAddress()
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
	return c.validateAccessRules()
}

func (c Config) validateAccessRules() error {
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
		if !isBinaryDayMask(r.DayMask) {
			return fmt.Errorf("access_rule[%d] invalid day_mask %q (want 7 chars of 0/1)", i, r.DayMask)
		}
		if vf := strings.TrimSpace(r.ValidFrom); vf != "" {
			if _, err := time.Parse(DateLayoutISO, vf); err != nil {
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
