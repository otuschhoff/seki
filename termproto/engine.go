package TermProto

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/config"
)

const (
	udpReadBufSize         = 2048
	offlineShutdownPerDev  = 3 * time.Second
	minRawHeaderBytes      = 4
	maxShutdownConcurrency = 32
)

// RawIOHook receives raw inbound ("rx") and outbound ("tx") UDP datagrams.
type RawIOHook func(dir string, peer netip.AddrPort, blockType, seq uint16, raw []byte)

// ConfigAuditHook receives every outbound terminal command sent via SendRecord.
type ConfigAuditHook func(terminalID, terminalName, addr, record, ackStatus string, sendErr error)

// Engine manages the UDP :30464 socket and one actor goroutine per configured terminal.
type Engine struct {
	cfg    config.Config
	logger *slog.Logger
	onBook BookingSink

	hookMu          sync.RWMutex
	rawIOHook       RawIOHook
	configAuditHook ConfigAuditHook

	conn *net.UDPConn

	srvIP [4]byte

	actorsMu     sync.RWMutex
	byIP         map[netip.Addr]*terminalActor
	byAddr       map[string]*terminalActor // 2-byte TermProto address ("@@", "A@", "CA", ...)
	actors       []*terminalActor
	actorCancels map[*terminalActor]context.CancelFunc
	runCtx       context.Context

	wg             sync.WaitGroup
	cancel         context.CancelFunc
	stopped        atomic.Bool
	droppedPackets atomic.Uint64
}

// SetRawIOHook registers (or clears if nil) a callback for raw UDP rx/tx capture.
func (e *Engine) SetRawIOHook(fn RawIOHook) {
	e.hookMu.Lock()
	e.rawIOHook = fn
	e.hookMu.Unlock()
}

// SetConfigAuditHook registers (or clears if nil) a callback for outbound config/auth auditing.
func (e *Engine) SetConfigAuditHook(fn ConfigAuditHook) {
	e.hookMu.Lock()
	e.configAuditHook = fn
	e.hookMu.Unlock()
}

// DroppedPackets returns the total number of inbound UDP packets dropped due to
// full per-terminal actor queues.
func (e *Engine) DroppedPackets() uint64 {
	return e.droppedPackets.Load()
}

// NewEngine creates a TermProto UDP Engine for all enabled terminals in cfg.
func NewEngine(cfg config.Config, onBook BookingSink, logger *slog.Logger) (*Engine, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	ackTO := cfg.Timings.AckTimeout.Std()
	aliveTO := cfg.Timings.AliveTimeout.Std()

	var srvIP [4]byte
	if cfg.HostIP != "" {
		addr, err := netip.ParseAddr(cfg.HostIP)
		if err != nil || !addr.Is4() {
			return nil, fmt.Errorf("host_ip %q must be an IPv4 address", cfg.HostIP)
		}
		srvIP = addr.As4()
	}

	e := &Engine{
		cfg:          cfg,
		logger:       logger.With("component", "TermProto"),
		onBook:       onBook,
		srvIP:        srvIP,
		byIP:         make(map[netip.Addr]*terminalActor),
		byAddr:       make(map[string]*terminalActor),
		actorCancels: make(map[*terminalActor]context.CancelFunc),
	}

	loc := cfg.Location()
	for _, tc := range cfg.Terminals {
		if tc.Disabled {
			continue
		}
		actor, ip, err := e.newActorForConfig(tc, loc, ackTO, aliveTO)
		if err != nil {
			return nil, err
		}
		e.byIP[ip] = actor
		for _, subAddr := range actor.addrs {
			if _, exists := e.byAddr[subAddr]; !exists {
				e.byAddr[subAddr] = actor
			}
		}
		e.actors = append(e.actors, actor)
	}
	return e, nil
}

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
		uint32(e.cfg.Timings.ConfigPollTimeout),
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

// Start binds the UDP socket and launches the receiver + per-terminal actor goroutines.
// The engine lifecycle is controlled explicitly by Stop() so graceful Offline-mode
// commands can still be transmitted after a parent signal context cancels.
func (e *Engine) Start(ctx context.Context) error {
	udpAddr, err := net.ResolveUDPAddr("udp", e.cfg.UDPListen)
	if err != nil {
		return fmt.Errorf("resolve udp_listen %q: %w", e.cfg.UDPListen, err)
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return fmt.Errorf("listen udp %q: %w", e.cfg.UDPListen, err)
	}
	e.conn = conn

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	e.cancel = cancel

	e.actorsMu.Lock()
	e.runCtx = runCtx
	for _, actor := range e.actors {
		a := actor
		aCtx, aCancel := context.WithCancel(runCtx)
		e.actorCancels[a] = aCancel
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			a.run(aCtx)
		}()
	}
	activeCount := len(e.actors)
	e.actorsMu.Unlock()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.receiveLoop(runCtx)
	}()

	e.logger.Info("TermProto UDP engine listening", "addr", conn.LocalAddr().String(), "terminals", activeCount, "read_only", e.cfg.ReadOnly)
	return nil
}

// LocalAddr returns the bound UDP address (useful in tests using :0).
func (e *Engine) LocalAddr() net.Addr {
	if e.conn == nil {
		return nil
	}
	return e.conn.LocalAddr()
}

// OperatingModeCommand maps a Seki operating mode name ("Online"/"T0",
// "Offline"/"T1", "Autonomous"/"T2") to its TermProto wire suffix.
func OperatingModeCommand(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "online", "t0":
		return OnlineModeCommand, true
	case "offline", "t1":
		return OfflineModeCommand, true
	case "autonomous", "t2":
		return AutonomousModeCommand, true
	default:
		return "", false
	}
}

// Stop gracefully switches all configured terminals (and sub-terminals) to the
// configured ShutdownMode in parallel per physical controller, then closes the UDP socket.
// Calling Stop multiple times is safe and idempotent.
func (e *Engine) Stop(ctx context.Context) error {
	if !e.stopped.CompareAndSwap(false, true) {
		return nil
	}
	if modeCmd, ok := OperatingModeCommand(e.cfg.ShutdownMode); ok && !e.cfg.ReadOnly && e.conn != nil {
		e.actorsMu.RLock()
		actorsSnap := append([]*terminalActor(nil), e.actors...)
		e.actorsMu.RUnlock()
		e.logger.Info("sending shutdown operating mode to terminals", "mode", e.cfg.ShutdownMode, "cmd", strings.TrimSpace(modeCmd), "controllers", len(actorsSnap))
		sem := make(chan struct{}, maxShutdownConcurrency)
		var offWG sync.WaitGroup
	shutdownLoop:
		for _, actor := range actorsSnap {
			a := actor
			select {
			case <-ctx.Done():
				break shutdownLoop
			case sem <- struct{}{}:
			}
			offWG.Add(1)
			go func() {
				defer offWG.Done()
				defer func() { <-sem }()
				defer func() {
					if r := recover(); r != nil {
						e.logger.Error("panic recovered during operating-mode shutdown", "terminal", a.cfg.Name, "panic", r, "stack", string(debug.Stack()))
					}
				}()
				for _, addr := range a.addrs {
					if ctx.Err() != nil {
						return
					}
					devCtx, devCancel := context.WithTimeout(ctx, offlineShutdownPerDev)
					_, _, err := a.SendRecord(devCtx, addr+modeCmd)
					devCancel()
					if err != nil {
						e.logger.Warn("failed to switch terminal operating mode on shutdown", "terminal", a.cfg.Name, "addr", addr, "err", err)
						return
					}
				}
			}()
		}
		offWG.Wait()
	}
	if e.cancel != nil {
		e.cancel()
	}
	var closeErr error
	if e.conn != nil {
		closeErr = e.conn.Close()
	}
	e.wg.Wait()
	return closeErr
}

func (e *Engine) invokeRawIOHook(dir string, peer netip.AddrPort, raw []byte) {
	e.hookMu.RLock()
	hook := e.rawIOHook
	e.hookMu.RUnlock()
	if hook == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			e.logger.Error("panic recovered in RawIOHook", "dir", dir, "peer", peer.String(), "panic", r, "stack", string(debug.Stack()))
		}
	}()
	var btype, seq uint16
	if len(raw) >= minRawHeaderBytes {
		seq = uint16(raw[0])<<8 | uint16(raw[1])
		btype = uint16(raw[2])<<8 | uint16(raw[3])
	}
	hook(dir, peer, btype, seq, raw)
}

func (e *Engine) invokeConfigAuditHook(terminalID, terminalName, addr, record, ackStr string, sendErr error) {
	e.hookMu.RLock()
	auditHook := e.configAuditHook
	e.hookMu.RUnlock()
	if auditHook == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			e.logger.Error("panic recovered in ConfigAuditHook", "terminal", terminalID, "addr", addr, "panic", r, "stack", string(debug.Stack()))
		}
	}()
	auditHook(terminalID, terminalName, addr, record, ackStr, sendErr)
}

func (e *Engine) sendUDP(dst netip.AddrPort, data []byte) error {
	if e.conn == nil {
		return errors.New("TermProto: UDP socket not started")
	}
	e.invokeRawIOHook("tx", dst, data)
	_, err := e.conn.WriteToUDPAddrPort(data, dst)
	return err
}

func (e *Engine) receiveLoop(ctx context.Context) {
	buf := make([]byte, udpReadBufSize)
	for {
		n, addrPort, err := e.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			e.logger.Error("UDP read error", "err", err)
			continue
		}
		e.dispatchDatagram(addrPort, buf[:n])
	}
}

func (e *Engine) dispatchDatagram(addrPort netip.AddrPort, raw []byte) {
	defer func() {
		if r := recover(); r != nil {
			e.logger.Error("panic recovered in UDP dispatch", "from", addrPort.String(), "panic", r, "stack", string(debug.Stack()))
		}
	}()
	e.invokeRawIOHook("rx", addrPort, raw)
	pkt, err := Decode(raw)
	if err != nil {
		e.logger.Warn("dropping malformed UDP packet", "from", addrPort.String(), "len", len(raw), "err", err)
		return
	}
	ip := addrPort.Addr().Unmap()
	e.actorsMu.RLock()
	actor, ok := e.byIP[ip]
	e.actorsMu.RUnlock()
	if !ok {
		e.logger.Warn("ignoring UDP packet from unconfigured IP", "from", addrPort.String(), "type", pkt.Type)
		return
	}
	select {
	case actor.inCh <- inboundDatagram{from: addrPort, pkt: pkt}:
	default:
		e.droppedPackets.Add(1)
		e.logger.Warn("terminal inbound queue full, dropping packet", "terminal", actor.cfg.Name, "seq", pkt.Seq)
	}
}

// IsDSTExtended reports whether TermProtoAddr expects the 23-byte extended DST
// parameter record ("<addr> >3E01MMDD00HHMM±HHMM") rather than the 14-byte legacy format.
func (e *Engine) IsDSTExtended(TermProtoAddr string) bool {
	e.actorsMu.RLock()
	actor, ok := e.byAddr[TermProtoAddr]
	e.actorsMu.RUnlock()
	if ok {
		return actor.isDSTExtended()
	}
	return true
}

// ControllerKey returns the physical controller IP owning TermProtoAddr, allowing
// callers to group sub-terminal batches onto a single sequential worker per IP.
func (e *Engine) ControllerKey(TermProtoAddr string) string {
	e.actorsMu.RLock()
	actor, ok := e.byAddr[TermProtoAddr]
	e.actorsMu.RUnlock()
	if ok {
		return actor.cfg.IP
	}
	return TermProtoAddr
}

// SendRecord routes a TermProto record (prefixed with 2-byte TermProto address) to its terminal actor.
func (e *Engine) SendRecord(ctx context.Context, TermProtoAddr string, record string) (uint16, string, error) {
	e.actorsMu.RLock()
	actor, ok := e.byAddr[TermProtoAddr]
	e.actorsMu.RUnlock()
	if !ok {
		return 0, "", fmt.Errorf("%w: address %q", ErrUnknownTerminal, TermProtoAddr)
	}
	status, dialog, err := actor.SendRecord(ctx, record)
	ackStr := "ok"
	if err != nil {
		ackStr = "error"
	} else if !IsAckOK(status) {
		ackStr = fmt.Sprintf("nack:0x%04x", status)
	}
	e.invokeConfigAuditHook(actor.cfg.TerminalID(), actor.cfg.Name, TermProtoAddr, record, ackStr, err)
	return status, dialog, err
}

// Addresses returns all routable 2-byte TermProto addresses (primary controllers
// plus RS-485 sub-terminals in DeviceRangeStart..DeviceRangeEnd), sorted.
func (e *Engine) Addresses() []string {
	e.actorsMu.RLock()
	addrs := make([]string, 0, len(e.byAddr))
	for addr := range e.byAddr {
		addrs = append(addrs, addr)
	}
	e.actorsMu.RUnlock()
	sort.Strings(addrs)
	return addrs
}

// SendToGIDDID routes a record by numeric GID/DID.
func (e *Engine) SendToGIDDID(ctx context.Context, gid, did int, record string) (uint16, string, error) {
	addr, err := FormatAddress(gid, did)
	if err != nil {
		return 0, "", err
	}
	return e.SendRecord(ctx, addr, record)
}

// Health returns a point-in-time snapshot of all configured terminals.
func (e *Engine) Health() []TerminalHealth {
	now := time.Now().UTC()
	e.actorsMu.RLock()
	actorsSnap := append([]*terminalActor(nil), e.actors...)
	e.actorsMu.RUnlock()
	out := make([]TerminalHealth, 0, len(actorsSnap))
	for _, a := range actorsSnap {
		out = append(out, a.health(now))
	}
	return out
}

// runPerController groups addrs by physical controller IP and runs fn sequentially
// for each address on a controller (one goroutine per controller IP) with panic recovery.
func (e *Engine) runPerController(ctx context.Context, addrs []string, fn func(addr string) error) error {
	if len(addrs) == 0 {
		return nil
	}
	byController := make(map[string][]string, len(addrs))
	for _, addr := range addrs {
		key := e.ControllerKey(addr)
		byController[key] = append(byController[key], addr)
	}
	for _, group := range byController {
		sort.Strings(group)
	}

	var (
		wg    sync.WaitGroup
		errMu sync.Mutex
		errs  []error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		errs = append(errs, err)
		errMu.Unlock()
	}

	for ctrlKey, ctrlGroup := range byController {
		key := ctrlKey
		group := ctrlGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					e.logger.Error("panic recovered in TermProto controller worker", "controller", key, "panic", r, "stack", string(debug.Stack()))
					recordErr(fmt.Errorf("controller %q panic: %v", key, r))
				}
			}()
			for _, addr := range group {
				if ctx.Err() != nil {
					recordErr(ctx.Err())
					return
				}
				recordErr(fn(addr))
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (e *Engine) sendOneChecked(ctx context.Context, addr, rec string) (transportAbort bool, err error) {
	status, _, sendErr := e.SendRecord(ctx, addr, rec)
	if sendErr != nil {
		if errors.Is(sendErr, ErrUnknownTerminal) {
			e.logger.Debug("skipping direct record for unconfigured terminal", "addr", addr)
			return true, nil
		}
		return true, fmt.Errorf("addr %q: %w", addr, sendErr)
	}
	if !IsAckOK(status) {
		return false, fmt.Errorf("addr %q returned non-OK AckStatus=0x%04x", addr, status)
	}
	return false, nil
}

// SendBatches delivers per-address TermProto record batches directly to terminals,
// parallelized across physical controllers (one sequential goroutine per controller IP)
// without any LegacyBridge staging-file or XML order serialization.
// Non-OK terminal ACK statuses are recorded while continuing the remaining records in
// the batch so trailing Y9 / >9 commit records still reach the terminal.
func (e *Engine) SendBatches(ctx context.Context, byAddr map[string][]string) error {
	addrs := make([]string, 0, len(byAddr))
	for addr, lines := range byAddr {
		if len(lines) > 0 {
			addrs = append(addrs, addr)
		}
	}
	return e.runPerController(ctx, addrs, func(addr string) error {
		var errs []error
		for _, rec := range byAddr[addr] {
			if ctx.Err() != nil {
				errs = append(errs, ctx.Err())
				break
			}
			abort, err := e.sendOneChecked(ctx, addr, rec)
			if err != nil {
				errs = append(errs, err)
			}
			if abort {
				break
			}
		}
		return errors.Join(errs...)
	})
}

// BroadcastCommit sends "<addr> >9" parameter commits directly to every configured terminal.
func (e *Engine) BroadcastCommit(ctx context.Context) error {
	addrs := e.Addresses()
	byAddr := make(map[string][]string, len(addrs))
	for _, addr := range addrs {
		byAddr[addr] = []string{addr + ParameterCommitCmd}
	}
	return e.SendBatches(ctx, byAddr)
}

// SyncDateTime sends "<addr> U1YYMMDDHHMMSS" clock updates directly to every configured terminal.
func (e *Engine) SyncDateTime(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		now = time.Now()
	}
	ts := now.In(e.cfg.Location()).Format(DateTimeWriteLayout)
	addrs := e.Addresses()
	byAddr := make(map[string][]string, len(addrs))
	for _, addr := range addrs {
		byAddr[addr] = []string{addr + DateTimeWritePrefix + ts}
	}
	return e.SendBatches(ctx, byAddr)
}

// SyncDST sends the 3-step DST schedule (T8 -> >3E01... -> >9) directly to every configured terminal.
// T8 triggers a status read on the terminal; IsDSTExtended(addr) selects the 14-byte vs 23-byte
// >3E01 record format from the terminal's observed SV program number (or configured program_number).
func (e *Engine) SyncDST(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		now = time.Now()
	}
	loc := e.cfg.Location()
	return e.runPerController(ctx, e.Addresses(), func(addr string) error {
		var errs []error
		if abort, err := e.sendOneChecked(ctx, addr, addr+ProgramNumberReadCmd); err != nil {
			errs = append(errs, err)
			if abort {
				return errors.Join(errs...)
			}
		}
		dstRec := FormatDSTRecord(addr, now, loc, e.IsDSTExtended(addr))
		if abort, err := e.sendOneChecked(ctx, addr, dstRec); err != nil {
			errs = append(errs, err)
			if abort {
				return errors.Join(errs...)
			}
		}
		if _, err := e.sendOneChecked(ctx, addr, addr+ParameterCommitCmd); err != nil {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})
}
