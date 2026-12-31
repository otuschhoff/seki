// Package engine implements modular, independently toggleable time-attendance,
// tariff-calculation, nightly target-check, portal-workflow, digest-mailer,
// CSV badge-export, and sync-trigger components for TimeAccess SQL stores.
package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/otuschhoff/seki/config"
)

// Component IDs used across YAML config, Control IPC, sekictl, and sekiweb.
const (
	ComponentPCClock        = "pc_clock"
	ComponentDayCalc        = "day_calc"
	ComponentTariffCalc     = "tariff_calc"
	ComponentTargetCheck    = "target_check"
	ComponentPortalWorkflow = "portal_workflow"
	ComponentDigestMailer   = "digest_mailer"
	ComponentBadgeExport    = "badge_export"
	ComponentSyncTrigger    = "sync_trigger"
)

const (
	defaultPoll2s            = 2 * time.Second
	defaultPoll10s           = 10 * time.Second
	defaultPoll1m            = 1 * time.Minute
	defaultPoll5m            = 5 * time.Minute
	defaultPoll30m           = 30 * time.Minute
	defaultLookbackMonths    = 1
	defaultNotifRetainDays   = 365
	defaultDedupLimit        = 10000
	defaultLogRetainDays     = 30
	defaultWorkflowExpiryDay = 90
	defaultDigestSubject     = "Time Management Digest"
)

// ComponentConfig defines scheduling, dry-run, and logging settings shared by
// every TimeEngine component. Every component defaults to Enabled: false so
// operators can shadow-test and enable components individually.
type ComponentConfig struct {
	Enabled     bool            `json:"enabled"`
	DryRun      bool            `json:"dry_run,omitempty"`
	Interval    config.Duration `json:"interval,omitempty"`
	DailyTimes  []string        `json:"daily_times,omitempty"`
	WindowStart string          `json:"window_start,omitempty"`
	WindowEnd   string          `json:"window_end,omitempty"`
	Weekdays    []string        `json:"weekdays,omitempty"`
	LogLevel    string          `json:"log_level,omitempty"`
}

// PCClockConfig configures the dbo.STEMPELUNGEN web/PC-clock poller.
type PCClockConfig struct {
	ComponentConfig

	RejectDuplicates bool `json:"reject_duplicates,omitempty"`
}

// DayCalcConfig configures the daily BUCHUNGEN / BUPAUSEN / TAGESPLAENE calculator.
type DayCalcConfig struct {
	ComponentConfig

	NoBreakKeys       []string `json:"no_break_keys,omitempty"`
	NoActualTimeKeys  []string `json:"no_actual_time_keys,omitempty"`
	NightShiftEnabled bool     `json:"night_shift_enabled,omitempty"`
}

// TariffCalcConfig configures the TARIFBEARBEITUNGEN / TARIFLOGIK / ZEITKONTENWERTE engine.
type TariffCalcConfig struct {
	ComponentConfig

	PrevDayOnly         bool `json:"prev_day_only"`
	UpdateFlagWatermark bool `json:"update_flag_watermark"`
}

// TargetCheckConfig configures nightly Sollzeitpruefung and audit-table housekeeping.
type TargetCheckConfig struct {
	ComponentConfig

	LookbackMonths            int  `json:"lookback_months,omitempty"`
	IncludeToday              bool `json:"include_today"`
	QueueTariff               bool `json:"queue_tariff"`
	NotificationRetentionDays int  `json:"notification_retention_days,omitempty"`
	DeduplicateLimit          int  `json:"deduplicate_limit,omitempty"`
	LogRetentionDays          int  `json:"log_retention_days,omitempty"`
}

// PortalWorkflowConfig configures ANTRAEGE and BUCHUNGSANTRAEGE workflow committers.
type PortalWorkflowConfig struct {
	ComponentConfig

	ExpiryDays int `json:"expiry_days,omitempty"`
}

// DigestMailerConfig configures periodic authenticated workflow digest emails
// delivered via github.com/otuschhoff/ztmail (Kerberos SASL GSSAPI by default,
// or explicit mTLS / SMTP AUTH EXTERNAL). Plaintext password auth and anonymous
// SMTP fallback are intentionally omitted.
type DigestMailerConfig struct {
	ComponentConfig

	Domain         string `json:"domain,omitempty"`           // AD DNS domain (e.g. "corp.example.com")
	Realm          string `json:"realm,omitempty"`            // optional Kerberos realm override (GSSAPI only; defaults to upper(Domain))
	Relay          string `json:"relay,omitempty"`            // optional relay host or host:port (defaults to "mailgw.<Domain>")
	Port           int    `json:"port,omitempty"`             // optional SMTP port (defaults to 25)
	Hostname       string `json:"hostname,omitempty"`         // optional EHLO hostname override
	SPN            string `json:"spn,omitempty"`              // optional SMTP SPN override (GSSAPI only; defaults to "smtp/<Relay>")
	Auth           string `json:"auth,omitempty"`             // "gssapi" (default), "mtls", or "mtls-external"
	TLSMode        string `json:"tls_mode,omitempty"`         // "required" (default STARTTLS), "implicit", or "off"
	CredSource     string `json:"cred_source,omitempty"`      // GSSAPI credential source: "", "auto", "keytab", "ccache", "sspi", "pkinit"
	KeytabPath     string `json:"keytab_path,omitempty"`      // GSSAPI keytab path
	CCachePath     string `json:"ccache_path,omitempty"`      // GSSAPI FILE credential cache path
	Principal      string `json:"principal,omitempty"`        // optional Kerberos principal selector
	ClientCertPath string `json:"client_cert_path,omitempty"` // mTLS PEM client certificate path
	ClientKeyPath  string `json:"client_key_path,omitempty"`  // mTLS PEM client private key path
	TLSCA          string `json:"tls_ca,omitempty"`           // optional PEM CA bundle path for SMTP server verification
	TLSRootMode    string `json:"tls_root_mode,omitempty"`    // "", "system", "append", or "replace"
	From           string `json:"from,omitempty"`             // optional envelope & header From override (required in mTLS modes)
	Subject        string `json:"subject,omitempty"`          // digest email subject
}

// BadgeExportConfig configures periodic CSV badge export to a target path.
type BadgeExportConfig struct {
	ComponentConfig

	OutputPath string `json:"output_path,omitempty"`
}

// SyncTriggerConfig configures dbo.AUSWEISWARTESCHLANGE and dbo.FLAGS (5555/5556) polling.
type SyncTriggerConfig struct {
	ComponentConfig

	BadgeQueueInterval config.Duration `json:"badge_queue_interval,omitempty"`
}

// Config groups all modular TimeEngine components. All components default to
// disabled (Enabled: false) unless explicitly enabled in configuration or via IPC.
type Config struct {
	Timezone       string               `json:"timezone,omitempty"`
	PCClock        PCClockConfig        `json:"pc_clock"`
	DayCalc        DayCalcConfig        `json:"day_calc"`
	TariffCalc     TariffCalcConfig     `json:"tariff_calc"`
	TargetCheck    TargetCheckConfig    `json:"target_check"`
	PortalWorkflow PortalWorkflowConfig `json:"portal_workflow"`
	DigestMailer   DigestMailerConfig   `json:"digest_mailer"`
	BadgeExport    BadgeExportConfig    `json:"badge_export"`
	SyncTrigger    SyncTriggerConfig    `json:"sync_trigger"`
}

// DefaultConfig returns sensible schedules matching standard TimeAccess
// operational cadences, with every component disabled by default.
func DefaultConfig() Config {
	return Config{
		Timezone: config.DefaultTimezone,
		PCClock: PCClockConfig{
			ComponentConfig:  ComponentConfig{Interval: config.Duration(defaultPoll2s)},
			RejectDuplicates: true,
		},
		DayCalc: DayCalcConfig{
			ComponentConfig:   ComponentConfig{Interval: config.Duration(defaultPoll1m)},
			NightShiftEnabled: true,
		},
		TariffCalc: TariffCalcConfig{
			ComponentConfig:     ComponentConfig{Interval: config.Duration(defaultPoll2s)},
			PrevDayOnly:         true,
			UpdateFlagWatermark: true,
		},
		TargetCheck: TargetCheckConfig{
			ComponentConfig:           ComponentConfig{DailyTimes: []string{"00:12"}},
			LookbackMonths:            defaultLookbackMonths,
			IncludeToday:              true,
			QueueTariff:               true,
			NotificationRetentionDays: defaultNotifRetainDays,
			DeduplicateLimit:          defaultDedupLimit,
			LogRetentionDays:          defaultLogRetainDays,
		},
		PortalWorkflow: PortalWorkflowConfig{
			ComponentConfig: ComponentConfig{Interval: config.Duration(defaultPoll2s)},
			ExpiryDays:      defaultWorkflowExpiryDay,
		},
		DigestMailer: DigestMailerConfig{
			ComponentConfig: ComponentConfig{
				Interval:    config.Duration(defaultPoll30m),
				WindowStart: "07:00",
				WindowEnd:   "20:00",
				Weekdays:    []string{"Mon", "Tue", "Wed", "Thu", "Fri"},
			},
			Subject: defaultDigestSubject,
		},
		BadgeExport: BadgeExportConfig{
			ComponentConfig: ComponentConfig{
				Interval:    config.Duration(defaultPoll5m),
				WindowStart: "09:15",
				WindowEnd:   "17:15",
				Weekdays:    []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat"},
			},
		},
		SyncTrigger: SyncTriggerConfig{
			ComponentConfig:    ComponentConfig{Interval: config.Duration(defaultPoll10s)},
			BadgeQueueInterval: config.Duration(defaultPoll1m),
		},
	}
}

// ApplyDefaults fills zero-valued schedule and parameter fields without
// overriding explicit Enabled or DryRun settings.
func (c *Config) ApplyDefaults() {
	def := DefaultConfig()
	if strings.TrimSpace(c.Timezone) == "" {
		c.Timezone = def.Timezone
	}
	fillCompDefaults(&c.PCClock.ComponentConfig, def.PCClock.ComponentConfig)
	fillCompDefaults(&c.DayCalc.ComponentConfig, def.DayCalc.ComponentConfig)
	fillCompDefaults(&c.TariffCalc.ComponentConfig, def.TariffCalc.ComponentConfig)
	fillCompDefaults(&c.TargetCheck.ComponentConfig, def.TargetCheck.ComponentConfig)
	fillCompDefaults(&c.PortalWorkflow.ComponentConfig, def.PortalWorkflow.ComponentConfig)
	fillCompDefaults(&c.DigestMailer.ComponentConfig, def.DigestMailer.ComponentConfig)
	fillCompDefaults(&c.BadgeExport.ComponentConfig, def.BadgeExport.ComponentConfig)
	fillCompDefaults(&c.SyncTrigger.ComponentConfig, def.SyncTrigger.ComponentConfig)

	if c.TargetCheck.LookbackMonths <= 0 {
		c.TargetCheck.LookbackMonths = def.TargetCheck.LookbackMonths
	}
	if c.TargetCheck.NotificationRetentionDays <= 0 {
		c.TargetCheck.NotificationRetentionDays = def.TargetCheck.NotificationRetentionDays
	}
	if c.TargetCheck.DeduplicateLimit <= 0 {
		c.TargetCheck.DeduplicateLimit = def.TargetCheck.DeduplicateLimit
	}
	if c.TargetCheck.LogRetentionDays <= 0 {
		c.TargetCheck.LogRetentionDays = def.TargetCheck.LogRetentionDays
	}
	if c.PortalWorkflow.ExpiryDays <= 0 {
		c.PortalWorkflow.ExpiryDays = def.PortalWorkflow.ExpiryDays
	}
	if strings.TrimSpace(c.DigestMailer.Subject) == "" {
		c.DigestMailer.Subject = def.DigestMailer.Subject
	}
	if c.SyncTrigger.BadgeQueueInterval <= 0 {
		c.SyncTrigger.BadgeQueueInterval = def.SyncTrigger.BadgeQueueInterval
	}
}

func fillCompDefaults(dst *ComponentConfig, def ComponentConfig) {
	if dst.Interval <= 0 && len(dst.DailyTimes) == 0 {
		dst.Interval = def.Interval
		if len(def.DailyTimes) > 0 {
			dst.DailyTimes = append([]string(nil), def.DailyTimes...)
		}
	}
	if dst.WindowStart == "" && dst.WindowEnd == "" {
		dst.WindowStart = def.WindowStart
		dst.WindowEnd = def.WindowEnd
	}
	if len(dst.Weekdays) == 0 && len(def.Weekdays) > 0 {
		dst.Weekdays = append([]string(nil), def.Weekdays...)
	}
}

// Location returns the configured *[time.Location], falling back to [time.Local].
func (c Config) Location() *time.Location {
	if tz := strings.TrimSpace(c.Timezone); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.Local
}

// Validate checks schedule syntax across all component configs.
func (c Config) Validate() error {
	checks := []struct {
		id  string
		cfg ComponentConfig
	}{
		{ComponentPCClock, c.PCClock.ComponentConfig},
		{ComponentDayCalc, c.DayCalc.ComponentConfig},
		{ComponentTariffCalc, c.TariffCalc.ComponentConfig},
		{ComponentTargetCheck, c.TargetCheck.ComponentConfig},
		{ComponentPortalWorkflow, c.PortalWorkflow.ComponentConfig},
		{ComponentDigestMailer, c.DigestMailer.ComponentConfig},
		{ComponentBadgeExport, c.BadgeExport.ComponentConfig},
		{ComponentSyncTrigger, c.SyncTrigger.ComponentConfig},
	}
	for _, ch := range checks {
		if err := validateComponentConfig(ch.id, ch.cfg); err != nil {
			return err
		}
	}
	return nil
}

func validateComponentConfig(id string, cfg ComponentConfig) error {
	if cfg.Interval < 0 {
		return fmt.Errorf("engine.%s.interval must be >= 0", id)
	}
	for _, t := range cfg.DailyTimes {
		if _, ok := ParseHHMM(t); !ok {
			return fmt.Errorf("engine.%s.daily_times contains invalid HH:MM %q", id, t)
		}
	}
	if cfg.WindowStart != "" {
		if _, ok := ParseHHMM(cfg.WindowStart); !ok {
			return fmt.Errorf("engine.%s.window_start invalid HH:MM %q", id, cfg.WindowStart)
		}
	}
	if cfg.WindowEnd != "" {
		if _, ok := ParseHHMM(cfg.WindowEnd); !ok {
			return fmt.Errorf("engine.%s.window_end invalid HH:MM %q", id, cfg.WindowEnd)
		}
	}
	for _, wd := range cfg.Weekdays {
		if _, ok := parseWeekday(wd); !ok {
			return fmt.Errorf("engine.%s.weekdays contains invalid weekday %q", id, wd)
		}
	}
	return nil
}
