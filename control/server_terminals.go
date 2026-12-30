package control

import (
	"context"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/termproto"
)

const (
	terminalProbeTimeout = 5 * time.Second
	probeWaveTimeout     = 25 * time.Second // below ipcWriteTimeout (30s) so >32-terminal batches do not starve
	maxProbeConcurrency  = 32
)

// TerminalInfoFromConfig maps a static TerminalConfig and optional live
// TerminalHealth snapshot into a TerminalInfo DTO.
func TerminalInfoFromConfig(tc config.TerminalConfig, h *termproto.TerminalHealth) TerminalInfo {
	ti := TerminalInfo{
		Name:             tc.Name,
		TerminalID:       tc.TerminalID(),
		Address:          tc.TerminalAddress(),
		IP:               tc.IP,
		Port:             tc.Port,
		GID:              tc.GID,
		DID:              tc.DID,
		DeviceRangeStart: tc.DeviceRangeStart,
		DeviceRangeEnd:   tc.DeviceRangeEnd,
		Model:            tc.Model,
		ProgramNumber:    tc.ProgramNumber,
		DSTExtended:      tc.IsDSTExtended(),
		Color:            tc.Color,
		BPS:              tc.BPS,
		Mode:             tc.Mode,
		Type:             tc.Type,
		Flags:            tc.Flags,
		Encoding:         string(tc.Encoding),
		Disabled:         tc.Disabled,
	}
	if h != nil {
		ti.Configured = h.Configured
		ti.Online = h.Online
		if h.ObservedProgram != "" {
			ti.ProgramNumber = h.ObservedProgram
		}
		ti.LastSeen = h.LastSeen
		ti.LastRecvSeq = h.LastRecvSeq
		ti.LastSentSeq = h.LastSentSeq
		ti.PacketsIn = h.PacketsIn
		ti.PacketsOut = h.PacketsOut
		ti.Retransmits = h.Retransmits
		ti.BookingsTotal = h.BookingsTotal
		ti.Nacks = h.Nacks
		ti.ConfigRequests = h.ConfigRequests
		ti.ConsecutiveTimeouts = h.ConsecutiveTimeouts
		ti.LastAckRTTMs = h.LastAckRTTMs
	}
	return ti
}

// MatchTerminal reports whether ti matches a user-supplied terminal identifier
// (TerminalID, Name, TermProto Address, or IP address).
func MatchTerminal(ti TerminalInfo, query string) bool {
	want := strings.TrimSpace(query)
	return strings.EqualFold(ti.TerminalID, want) ||
		strings.EqualFold(ti.Name, want) ||
		ti.Address == want ||
		strings.EqualFold(ti.IP, want)
}

func (s *Server) collectTerminals() []TerminalInfo {
	cfg := s.daemon.Config()
	healthByTID := make(map[string]termproto.TerminalHealth, len(cfg.Terminals))
	for _, h := range s.daemon.Health() {
		healthByTID[h.TerminalID] = h
	}
	out := make([]TerminalInfo, 0, len(cfg.Terminals))
	for _, tc := range cfg.Terminals {
		var hp *termproto.TerminalHealth
		if h, ok := healthByTID[tc.TerminalID()]; ok {
			hp = &h
		}
		out = append(out, TerminalInfoFromConfig(tc, hp))
	}
	return out
}

func (s *Server) handleListTerminals(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, TerminalsResponse{Terminals: s.collectTerminals()})
}

func (s *Server) handleGetTerminal(w http.ResponseWriter, r *http.Request) {
	want := strings.TrimSpace(r.PathValue("id"))
	cfg := s.daemon.Config()
	for _, tc := range cfg.Terminals {
		ti := TerminalInfoFromConfig(tc, nil)
		if !MatchTerminal(ti, want) {
			continue
		}
		for _, h := range s.daemon.Health() {
			if h.TerminalID == ti.TerminalID {
				ti = TerminalInfoFromConfig(tc, &h)
				break
			}
		}
		writeJSON(w, http.StatusOK, ti)
		return
	}
	writeErrorJSON(w, http.StatusNotFound, fmt.Sprintf("terminal %q not found", want))
}

type terminalResetter interface {
	ResetTerminal(ctx context.Context, addr string) error
}

func (s *Server) handleResetTerminal(w http.ResponseWriter, r *http.Request) {
	want := strings.TrimSpace(r.PathValue("id"))
	cfg := s.daemon.Config()
	for _, tc := range cfg.Terminals {
		ti := TerminalInfoFromConfig(tc, nil)
		if !MatchTerminal(ti, want) {
			continue
		}
		if tc.Disabled {
			writeErrorJSON(w, http.StatusConflict, fmt.Sprintf("terminal %s (%s) is disabled", ti.Name, ti.TerminalID))
			return
		}
		resetter, ok := s.daemon.(terminalResetter)
		if !ok {
			writeErrorJSON(w, http.StatusNotImplemented, "terminal reset not supported by daemon")
			return
		}
		if err := resetter.ResetTerminal(r.Context(), ti.Address); err != nil {
			s.auditAdminAction(r, "terminal_reset", ti.TerminalID, ti.Address, err)
			writeErrorJSON(w, http.StatusBadGateway, err.Error())
			return
		}
		s.auditAdminAction(r, "terminal_reset", ti.TerminalID, ti.Address, nil)
		staged := s.currentTerminalMode() == config.TerminalModeManualConfirm
		writeJSON(w, http.StatusOK, TerminalResetResponse{
			TerminalID: ti.TerminalID,
			Address:    ti.Address,
			Name:       ti.Name,
			IP:         ti.IP,
			ReadOnly:   cfg.ReadOnly,
			ResetSent:  !cfg.ReadOnly && !staged,
			Staged:     staged,
		})
		return
	}
	writeErrorJSON(w, http.StatusNotFound, fmt.Sprintf("terminal %q not found", want))
}

func parseOptionalBoolQuery(raw string, defaultVal bool) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return defaultVal
	}
	return s == "1" || s == "true" || s == "yes" || s == "on"
}

func probeFlightKey(want string, targets []config.TerminalConfig, opts ProbeOptions) string {
	var b strings.Builder
	if opts.ICMP {
		b.WriteString("i1:")
	} else {
		b.WriteString("i0:")
	}
	if opts.T8 {
		b.WriteString("t1:")
	} else {
		b.WriteString("t0:")
	}
	if want == "" {
		b.WriteByte('*')
		return b.String()
	}
	if len(targets) == 1 {
		b.WriteString(targets[0].TerminalID())
		return b.String()
	}
	for i, tc := range targets {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(tc.TerminalID())
	}
	return b.String()
}

func filterProbeTargets(all []config.TerminalConfig, want string) []config.TerminalConfig {
	var targets []config.TerminalConfig
	for _, tc := range all {
		if want == "" || MatchTerminal(TerminalInfoFromConfig(tc, nil), want) {
			targets = append(targets, tc)
		}
	}
	return targets
}

func (s *Server) handleProbeTerminals(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	want := strings.TrimSpace(q.Get("id"))
	opts := ProbeOptions{
		ICMP: parseOptionalBoolQuery(q.Get("icmp"), true),
		T8:   parseOptionalBoolQuery(q.Get("t8"), true),
	}
	if !opts.ICMP && !opts.T8 {
		writeErrorJSON(w, http.StatusBadRequest, "at least one of icmp or t8 must be enabled")
		return
	}
	cfg := s.daemon.Config()
	targets := filterProbeTargets(cfg.Terminals, want)
	if want != "" && len(targets) == 0 {
		writeErrorJSON(w, http.StatusNotFound, fmt.Sprintf("terminal %q not found", want))
		return
	}

	// Coalesce concurrent probe waves by canonical target TerminalID(s) and probe
	// mode so case-sensitive TermProto addresses ('A@' vs 'a@') never collide.
	key := probeFlightKey(want, targets, opts)
	s.probeMu.Lock()
	flight, joined := s.probeFlights[key]
	if !joined {
		flight = &probeFlight{done: make(chan struct{})}
		s.probeFlights[key] = flight
	}
	s.probeMu.Unlock()

	if !joined {
		parentCtx := context.WithoutCancel(r.Context())
		go func() {
			waveCtx, waveCancel := context.WithTimeout(parentCtx, probeWaveTimeout)
			stopCancel := make(chan struct{})
			go func() {
				select {
				case <-s.stopCh:
					waveCancel()
				case <-stopCancel:
				}
			}()
			defer func() {
				close(stopCancel)
				waveCancel()
				if rec := recover(); rec != nil {
					s.logger.ErrorContext(waveCtx, "panic recovered in terminal probe wave", "key", key, "panic", rec, "stack", string(debug.Stack()))
					flight.err = fmt.Errorf("internal probe panic: %v", rec)
				}
				s.probeMu.Lock()
				delete(s.probeFlights, key)
				s.probeMu.Unlock()
				close(flight.done)
			}()
			flight.results = s.executeProbeWave(waveCtx, cfg, targets, opts)
		}()
	}

	select {
	case <-flight.done:
		if flight.err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, flight.err.Error())
			return
		}
		cp := append([]TerminalProbeResult(nil), flight.results...)
		writeJSON(w, http.StatusOK, TerminalProbeResponse{Results: cp})
	case <-r.Context().Done():
		writeErrorJSON(w, http.StatusRequestTimeout, r.Context().Err().Error())
	}
}

func (s *Server) executeProbeWave(ctx context.Context, cfg config.Config, targets []config.TerminalConfig, opts ProbeOptions) []TerminalProbeResult {
	healthByTID := make(map[string]termproto.TerminalHealth, len(cfg.Terminals))
	for _, h := range s.daemon.Health() {
		healthByTID[h.TerminalID] = h
	}
	prober, canProbe := s.daemon.(TerminalProber)
	pinger, canICMP := s.daemon.(TerminalICMPPinger)

	results := make([]TerminalProbeResult, len(targets))
	sem := make(chan struct{}, maxProbeConcurrency)
	var wg sync.WaitGroup
	for i, tc := range targets {
		res := initialProbeResult(tc, healthByTID[tc.TerminalID()], cfg.ReadOnly)
		if tc.Disabled {
			results[i] = res
			continue
		}
		runT8 := opts.T8 && !cfg.ReadOnly && canProbe
		runICMP := opts.ICMP && canICMP
		if !runT8 && !runICMP {
			res.Reachable = res.Online
			if !res.Online {
				res.Error = "offline (passive check; read-only mode)"
			}
			results[i] = res
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			res.Error = ctx.Err().Error()
			results[i] = res
			continue
		}
		wg.Go(func() {
			defer func() { <-sem }()
			results[i] = s.probeOneTerminal(ctx, prober, pinger, runICMP, runT8, opts.T8, tc, res)
		})
	}
	wg.Wait()
	return results
}

func initialProbeResult(tc config.TerminalConfig, h termproto.TerminalHealth, readOnly bool) TerminalProbeResult {
	prog := tc.ProgramNumber
	if h.ObservedProgram != "" {
		prog = h.ObservedProgram
	}
	return TerminalProbeResult{
		TerminalID:    tc.TerminalID(),
		Address:       tc.TerminalAddress(),
		Name:          tc.Name,
		IP:            tc.IP,
		Disabled:      tc.Disabled,
		ReadOnly:      readOnly,
		Online:        h.Online,
		ProgramNumber: prog,
		LastSeen:      h.LastSeen,
	}
}

func (s *Server) probeOneTerminal(
	ctx context.Context,
	prober TerminalProber,
	pinger TerminalICMPPinger,
	runICMP, runT8, wantT8 bool,
	tc config.TerminalConfig,
	res TerminalProbeResult,
) TerminalProbeResult {
	defer func() {
		if rec := recover(); rec != nil {
			s.logger.ErrorContext(ctx, "panic recovered during terminal probe",
				"terminal", tc.Name,
				"addr", tc.TerminalAddress(),
				"panic", rec,
				"stack", string(debug.Stack()),
			)
			res.Error = fmt.Sprintf("internal probe panic: %v", rec)
		}
	}()
	const microsPerMS = float64(time.Millisecond / time.Microsecond)
	if runICMP && pinger != nil {
		iCtx, iCancel := context.WithTimeout(ctx, terminalProbeTimeout)
		rtt, err := pinger.PingTerminalICMP(iCtx, tc.IP)
		iCancel()
		ok := err == nil
		res.ICMPReachable = &ok
		res.ICMPLatencyMS = float64(rtt.Microseconds()) / microsPerMS
		if err != nil {
			res.ICMPError = err.Error()
		}
	}
	if !runT8 {
		return finalizeNonT8Probe(res, wantT8)
	}
	pCtx, cancel := context.WithTimeout(ctx, terminalProbeTimeout)
	defer cancel()
	start := time.Now()
	ack, err := prober.ProbeTerminal(pCtx, tc.TerminalAddress())
	res.LatencyMS = float64(time.Since(start).Microseconds()) / microsPerMS
	res.AckStatus = ack
	switch {
	case err != nil:
		res.Error = err.Error()
	case !termproto.IsAckOK(ack):
		res.Error = fmt.Sprintf("terminal NACK (0x%04x)", ack)
	default:
		res.Reachable = true
	}
	return res
}

func finalizeNonT8Probe(res TerminalProbeResult, wantT8 bool) TerminalProbeResult {
	if wantT8 {
		res.Reachable = res.Online
		if !res.Online {
			res.Error = "offline (passive check; read-only mode)"
		}
		return res
	}
	res.Reachable = res.ICMPReachable != nil && *res.ICMPReachable
	res.LatencyMS = res.ICMPLatencyMS
	if !res.Reachable {
		res.Error = res.ICMPError
	}
	return res
}
