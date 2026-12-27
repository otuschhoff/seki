package TermProto

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"time"

	"github.com/otuschhoff/seki/config"
)

func (e *Engine) newActorForConfig(tc config.TerminalConfig, loc *time.Location, ackTO, aliveTO time.Duration) (*terminalActor, netip.Addr, error) {
	ip, err := netip.ParseAddr(tc.IP)
	if err != nil {
		return nil, netip.Addr{}, fmt.Errorf("terminal %s invalid IP %q: %w", tc.Name, tc.IP, err)
	}
	addrSet := map[string]struct{}{tc.TermProtoAddress(): {}}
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
		e.cfg.ReadOnly,
		e.sendUDP,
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

// ReloadTerminals hot-reloads the engine's terminal actor set without restarting
// the UDP socket or interrupting unchanged terminals.
func (e *Engine) ReloadTerminals(terminals []config.TerminalConfig) (added, updated, removed int, err error) {
	if e.stopped.Load() {
		return 0, 0, 0, errors.New("TermProto: engine is stopped")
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
		return 0, 0, 0, errors.New("TermProto: engine is stopped")
	}

	newByIP := make(map[netip.Addr]*terminalActor, len(cfgCopy.Terminals))
	newByAddr := make(map[string]*terminalActor, len(cfgCopy.Terminals))
	newActors := make([]*terminalActor, 0, len(cfgCopy.Terminals))
	newCancels := make(map[*terminalActor]context.CancelFunc, len(cfgCopy.Terminals))
	kept := make(map[*terminalActor]struct{}, len(e.actors))
	var toStart []*terminalActor

	for _, tc := range cfgCopy.Terminals {
		if tc.Disabled {
			continue
		}
		ip, parseErr := netip.ParseAddr(tc.IP)
		if parseErr != nil {
			e.actorsMu.Unlock()
			return 0, 0, 0, fmt.Errorf("terminal %s invalid IP %q: %w", tc.Name, tc.IP, parseErr)
		}
		if existing, ok := e.byIP[ip]; ok && terminalConfigEqual(existing.cfg, tc) {
			kept[existing] = struct{}{}
			newByIP[ip] = existing
			for _, subAddr := range existing.addrs {
				if _, exists := newByAddr[subAddr]; !exists {
					newByAddr[subAddr] = existing
				}
			}
			newActors = append(newActors, existing)
			if cancelFn, ok := e.actorCancels[existing]; ok {
				newCancels[existing] = cancelFn
			}
			continue
		}
		if _, hadIP := e.byIP[ip]; hadIP {
			updated++
		} else {
			added++
		}
		actor, ipAddr, buildErr := e.newActorForConfig(tc, loc, ackTO, aliveTO)
		if buildErr != nil {
			e.actorsMu.Unlock()
			return 0, 0, 0, buildErr
		}
		newByIP[ipAddr] = actor
		for _, subAddr := range actor.addrs {
			if _, exists := newByAddr[subAddr]; !exists {
				newByAddr[subAddr] = actor
			}
		}
		newActors = append(newActors, actor)
		toStart = append(toStart, actor)
	}

	var stoppedDone []<-chan struct{}
	for _, oldActor := range e.actors {
		if _, isKept := kept[oldActor]; isKept {
			continue
		}
		if _, replaced := newByIP[oldActor.peerIP]; !replaced {
			removed++
		}
		if cancelFn, ok := e.actorCancels[oldActor]; ok {
			cancelFn()
			stoppedDone = append(stoppedDone, oldActor.doneCh)
		}
	}

	e.cfg.Terminals = cfgCopy.Terminals
	e.byIP = newByIP
	e.byAddr = newByAddr
	e.actors = newActors
	e.actorCancels = newCancels

	if e.runCtx != nil {
		for _, actor := range toStart {
			a := actor
			aCtx, aCancel := context.WithCancel(e.runCtx)
			e.actorCancels[a] = aCancel
			e.wg.Add(1)
			go func() {
				defer e.wg.Done()
				a.run(aCtx)
			}()
		}
	}
	e.actorsMu.Unlock()

	for _, ch := range stoppedDone {
		<-ch
	}
	e.logger.Info("reloaded TermProto terminals", "added", added, "updated", updated, "removed", removed, "active", len(newActors))
	return added, updated, removed, nil
}
