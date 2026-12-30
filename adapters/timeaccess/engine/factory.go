package engine

import (
	"fmt"
	"log/slog"
)

// NewDefaultEngine constructs an Engine with all 8 modular TimeAccess
// components registered according to cfg. Every component remains disabled
// unless its own Enabled flag is set to true.
func NewDefaultEngine(cfg Config, sqlStore SQLProvider, syncer SyncActions, logger *slog.Logger) (*Engine, *DayCalcComponent, error) {
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	loc := cfg.Location()
	eng := NewEngine(loc, logger)

	dayCalc := NewDayCalcComponent(sqlStore, cfg.DayCalc, loc)
	pcClock := NewPCClockComponent(sqlStore, dayCalc, cfg.PCClock, loc)
	tariffCalc := NewTariffCalcComponent(sqlStore, cfg.TariffCalc, loc)
	targetCheck := NewTargetCheckComponent(sqlStore, dayCalc, cfg.TargetCheck, loc)
	portalWF := NewPortalWorkflowComponent(sqlStore, dayCalc, cfg.PortalWorkflow, loc)
	digestMailer := NewDigestMailerComponent(sqlStore, cfg.DigestMailer)
	badgeExport := NewBadgeExportComponent(sqlStore, cfg.BadgeExport)
	syncTrigger := NewSyncTriggerComponent(sqlStore, syncer, cfg.SyncTrigger)

	regs := []struct {
		comp Component
		cc   ComponentConfig
	}{
		{pcClock, cfg.PCClock.ComponentConfig},
		{dayCalc, cfg.DayCalc.ComponentConfig},
		{tariffCalc, cfg.TariffCalc.ComponentConfig},
		{targetCheck, cfg.TargetCheck.ComponentConfig},
		{portalWF, cfg.PortalWorkflow.ComponentConfig},
		{digestMailer, cfg.DigestMailer.ComponentConfig},
		{badgeExport, cfg.BadgeExport.ComponentConfig},
		{syncTrigger, cfg.SyncTrigger.ComponentConfig},
	}
	for _, r := range regs {
		if err := eng.Register(r.comp, r.cc); err != nil {
			return nil, nil, fmt.Errorf("register %s: %w", r.comp.ID(), err)
		}
	}
	return eng, dayCalc, nil
}
