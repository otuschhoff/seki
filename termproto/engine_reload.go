package termproto

import (
	"context"
	"fmt"
	"net/netip"
	"sort"
	"time"

	"github.com/otuschhoff/seki/config"
)

func indexActorAddrs(byAddr map[string]*terminalActor, actor *terminalActor) {
	for _, subAddr := range actor.addrs {
		if _, exists := byAddr[subAddr]; !exists {
			byAddr[subAddr] = actor
		}
	}
}

func (e *Engine) newActorForConfig(tc config.TerminalConfig, loc *time.Location, ackTO, aliveTO time.Duration) (*terminalActor, netip.Addr, error) {
	ip, err := netip.ParseAddr(tc.IP)
	if err != nil {
		return nil, netip.Addr{}, fmt.Errorf("terminal %s invalid IP %q: %w", tc.Name, tc.IP, err)
	}
	ip = ip.Unmap()
	addrSet := map[string]struct{}{tc.TerminalAddress(): {}}
	if tc.DeviceRangeEnd > tc.DeviceRangeStart || tc.DeviceRangeStart > 0 {
		for did := tc.DeviceRangeStart; did <= tc.DeviceRangeEnd; did++ {
			if subAddr, err := FormatAddress(tc.GID, did); err == nil {
				addrSet[subAddr] = struct{}{}
			}
		}
	}
	ctrlAddrs := make([]string, 0, len(addrSet))
	for a := range addrSet {
		ctrlAddrs = append(ctrlAddrs, a)
	}
	sort.Strings(ctrlAddrs)

	actor := newTerminalActor(
		tc,
		ctrlAddrs,
		ip,
		e.srvIP,
		loc,
		clampUint32(e.cfg.Timings.ConfigPollTimeout),
		ackTO,
		e.cfg.Timings.MaxRetries,
		aliveTO,
		e.readOnly.Load(),
		e.sendUDP,
		e.releaseRXPayloadBuf,
		e.onBook,
		e.logger,
	)
	return actor, ip, nil
}

func terminalConfigEqual(a, b config.TerminalConfig) bool {
	dstEq := (a.DSTExtended == nil && b.DSTExtended == nil) ||
		(a.DSTExtended != nil && b.DSTExtended != nil && *a.DSTExtended == *b.DSTExtended)
	return a.Name == b.Name &&
		a.IP == b.IP &&
		a.Port == b.Port &&
		a.GID == b.GID &&
		a.DID == b.DID &&
		a.DeviceRangeStart == b.DeviceRangeStart &&
		a.DeviceRangeEnd == b.DeviceRangeEnd &&
		a.Model == b.Model &&
		a.ProgramNumber == b.ProgramNumber &&
		dstEq &&
		a.BPS == b.BPS &&
		a.Mode == b.Mode &&
		a.Type == b.Type &&
		a.Flags == b.Flags &&
		a.Encoding == b.Encoding &&
		a.Disabled == b.Disabled
}

type reloadPlan struct {
	byIP    map[netip.Addr]*terminalActor
	byAddr  map[string]*terminalActor
	actors  []*terminalActor
	cancels map[*terminalActor]context.CancelFunc
	kept    map[*terminalActor]struct{}
	toStart []*terminalActor
	added   int
	updated int
}

// buildReloadPlanLocked constructs the next actor routing tables against e's
// current actor set while the caller holds e.actorsMu.
func (e *Engine) buildReloadPlanLocked(
	terminals []config.TerminalConfig,
	loc *time.Location,
	ackTO, aliveTO time.Duration,
) (reloadPlan, error) {
	n := len(terminals)
	plan := reloadPlan{
		byIP:    make(map[netip.Addr]*terminalActor, n),
		byAddr:  make(map[string]*terminalActor, n),
		actors:  make([]*terminalActor, 0, n),
		cancels: make(map[*terminalActor]context.CancelFunc, n),
		kept:    make(map[*terminalActor]struct{}, len(e.actors)),
	}

	for _, tc := range terminals {
		if tc.Disabled {
			continue
		}
		ip, err := netip.ParseAddr(tc.IP)
		if err != nil {
			return reloadPlan{}, fmt.Errorf("terminal %s invalid IP %q: %w", tc.Name, tc.IP, err)
		}
		ip = ip.Unmap()
		if existing, ok := e.byIP[ip]; ok && terminalConfigEqual(existing.cfg, tc) {
			plan.kept[existing] = struct{}{}
			plan.byIP[ip] = existing
			indexActorAddrs(plan.byAddr, existing)
			plan.actors = append(plan.actors, existing)
			if cancelFn, ok := e.actorCancels[existing]; ok {
				plan.cancels[existing] = cancelFn
			}
			continue
		}
		if _, hadIP := e.byIP[ip]; hadIP {
			plan.updated++
		} else {
			plan.added++
		}
		actor, ipAddr, err := e.newActorForConfig(tc, loc, ackTO, aliveTO)
		if err != nil {
			return reloadPlan{}, err
		}
		plan.byIP[ipAddr] = actor
		indexActorAddrs(plan.byAddr, actor)
		plan.actors = append(plan.actors, actor)
		plan.toStart = append(plan.toStart, actor)
	}
	return plan, nil
}

// ReloadTerminals hot-reloads the engine's terminal actor set without restarting
// the UDP socket or interrupting unchanged terminals.
func (e *Engine) ReloadTerminals(terminals []config.TerminalConfig) (int, int, int, error) {
	if e.stopped.Load() {
		return 0, 0, 0, ErrEngineStopped
	}

	e.actorsMu.RLock()
	cfgCopy := e.cfg
	e.actorsMu.RUnlock()
	cfgCopy.Terminals = append([]config.TerminalConfig(nil), terminals...)
	cfgCopy.ApplyDefaults()
	if err := cfgCopy.Validate(); err != nil {
		return 0, 0, 0, fmt.Errorf("validate reloaded terminals: %w", err)
	}

	loc := cfgCopy.Location()
	ackTO := cfgCopy.Timings.AckTimeout.Std()
	aliveTO := cfgCopy.Timings.AliveTimeout.Std()

	e.actorsMu.Lock()
	if e.stopped.Load() {
		e.actorsMu.Unlock()
		return 0, 0, 0, ErrEngineStopped
	}

	plan, err := e.buildReloadPlanLocked(cfgCopy.Terminals, loc, ackTO, aliveTO)
	if err != nil {
		e.actorsMu.Unlock()
		return 0, 0, 0, err
	}

	removed := 0
	var stoppedDone []<-chan struct{}
	for _, oldActor := range e.actors {
		if _, isKept := plan.kept[oldActor]; isKept {
			continue
		}
		if _, replaced := plan.byIP[oldActor.peerIP]; !replaced {
			removed++
		}
		if cancelFn, ok := e.actorCancels[oldActor]; ok {
			cancelFn()
			stoppedDone = append(stoppedDone, oldActor.doneCh)
		}
	}

	e.cfg.Terminals = cfgCopy.Terminals
	e.byIP = plan.byIP
	e.byAddr = plan.byAddr
	e.actors = plan.actors
	e.actorCancels = plan.cancels

	if e.started {
		for _, actor := range plan.toStart {
			aCtx, aCancel := context.WithCancel(context.Background())
			e.actorCancels[actor] = aCancel
			e.wg.Go(func() {
				actor.run(aCtx)
			})
		}
	}
	e.actorsMu.Unlock()

	for _, ch := range stoppedDone {
		<-ch
	}
	e.logger.Info("reloaded termproto terminals",
		"added", plan.added, "updated", plan.updated, "removed", removed, "active", len(plan.actors))
	return plan.added, plan.updated, removed, nil
}
