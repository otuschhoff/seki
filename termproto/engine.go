package termproto

import (
	"context"
	"encoding/binary"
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

	conn   atomic.Pointer[net.UDPConn]
	rxPool sync.Pool

	srvIP [4]byte

	actorsMu     sync.RWMutex
	started      bool
	byIP         map[netip.Addr]*terminalActor
	byAddr       map[string]*terminalActor // 2-byte TermProto address ("@@", "A@", "CA", ...)
	actors       []*terminalActor
	actorCancels map[*terminalActor]context.CancelFunc
	recvCancel   context.CancelFunc

	wg             sync.WaitGroup
	stopped        atomic.Bool
	readOnly       atomic.Bool
	droppedPackets atomic.Uint64
}

// ReadOnly reports whether outbound terminal transmission is currently suppressed.
func (e *Engine) ReadOnly() bool {
	return e.readOnly.Load()
}

// SetReadOnly atomically toggles outbound terminal write suppression across
// the engine and all running terminal actors at runtime.
func (e *Engine) SetReadOnly(ro bool) {
	e.readOnly.Store(ro)
	e.actorsMu.RLock()
	for _, actor := range e.actors {
		actor.readOnly.Store(ro)
	}
	e.actorsMu.RUnlock()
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
		logger:       logger.With("component", "termproto"),
		onBook:       onBook,
		srvIP:        srvIP,
		byIP:         make(map[netip.Addr]*terminalActor),
		byAddr:       make(map[string]*terminalActor),
		actorCancels: make(map[*terminalActor]context.CancelFunc),
		rxPool: sync.Pool{
			New: func() any {
				return new([MaxPacketLen]byte)
			},
		},
	}
	e.readOnly.Store(cfg.EffectiveTerminalMode() == config.TerminalModeReadOnly)

	savedSeq := loadTerminalSeqState(cfg.DataDir, e.logger)
	loc := cfg.Location()
	for _, tc := range cfg.Terminals {
		if tc.Disabled {
			continue
		}
		actor, ip, err := e.newActorForConfig(tc, loc, ackTO, aliveTO)
		if err != nil {
			return nil, err
		}
		if seq, ok := savedSeq[tc.TerminalID()]; ok {
			actor.lastRecvSeq = seq
		}
		e.byIP[ip] = actor
		indexActorAddrs(e.byAddr, actor)
		e.actors = append(e.actors, actor)
	}
	return e, nil
}

// Start binds the UDP socket and launches the receiver + per-terminal actor goroutines.
// The engine lifecycle is controlled explicitly by [Engine.Stop] so graceful Offline-mode
// commands can still be transmitted after a parent signal context cancels.
// Calling Start more than once returns [ErrEngineStarted]; calling Start after
// [Engine.Stop] returns [ErrEngineStopped].
func (e *Engine) Start(ctx context.Context) error {
	e.actorsMu.Lock()
	defer e.actorsMu.Unlock()
	if e.stopped.Load() {
		return ErrEngineStopped
	}
	if e.started {
		return ErrEngineStarted
	}

	udpAddr, err := net.ResolveUDPAddr("udp", e.cfg.UDPListen)
	if err != nil {
		return fmt.Errorf("resolve udp_listen %q: %w", e.cfg.UDPListen, err)
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return fmt.Errorf("listen udp %q: %w", e.cfg.UDPListen, err)
	}
	disableUDPConnReset(conn)
	e.conn.Store(conn)
	e.started = true

	baseCtx := context.WithoutCancel(ctx)
	recvCtx, recvCancel := context.WithCancel(baseCtx)
	e.recvCancel = recvCancel

	for _, actor := range e.actors {
		aCtx, aCancel := context.WithCancel(baseCtx)
		e.actorCancels[actor] = aCancel
		e.wg.Go(func() {
			actor.run(aCtx)
		})
	}
	activeCount := len(e.actors)

	e.wg.Go(func() {
		e.receiveLoop(recvCtx, conn)
	})

	e.logger.InfoContext(ctx, "termproto UDP engine listening", "addr", conn.LocalAddr().String(), "terminals", activeCount, "read_only", e.readOnly.Load())
	return nil
}

// LocalAddr returns the bound UDP address (useful in tests using :0), or nil if not started.
func (e *Engine) LocalAddr() net.Addr {
	if c := e.conn.Load(); c != nil {
		return c.LocalAddr()
	}
	return nil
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
	// Synchronize with any concurrent ReloadTerminals holding actorsMu so no
	// new actor goroutine starts after we enter e.wg.Wait().
	e.actorsMu.Lock()
	actorsSnap := append([]*terminalActor(nil), e.actors...)
	e.actorsMu.Unlock()

	if modeCmd, ok := OperatingModeCommand(e.cfg.ShutdownMode); ok && !e.readOnly.Load() && e.conn.Load() != nil {
		e.sendShutdownMode(ctx, actorsSnap, modeCmd)
	}

	e.actorsMu.Lock()
	if e.recvCancel != nil {
		e.recvCancel()
	}
	for _, cancelFn := range e.actorCancels {
		cancelFn()
	}
	e.actorsMu.Unlock()

	var closeErr error
	if c := e.conn.Load(); c != nil {
		closeErr = c.Close()
	}
	e.wg.Wait()

	// Persist per-terminal lastRecvSeq so a retried DataEight arriving right
	// after a sekid restart is ACKed without duplicating the SQL booking.
	e.actorsMu.RLock()
	seqByTID := make(map[string]uint16, len(e.actors))
	for _, actor := range e.actors {
		actor.mu.RLock()
		seqByTID[actor.cfg.TerminalID()] = actor.lastRecvSeq
		actor.mu.RUnlock()
	}
	e.actorsMu.RUnlock()
	saveTerminalSeqState(e.cfg.DataDir, seqByTID, e.logger)
	return closeErr
}

func (e *Engine) sendShutdownMode(ctx context.Context, actors []*terminalActor, modeCmd string) {
	e.logger.InfoContext(ctx, "sending shutdown operating mode to terminals",
		"mode", e.cfg.ShutdownMode, "cmd", strings.TrimSpace(modeCmd), "controllers", len(actors))
	sem := make(chan struct{}, maxShutdownConcurrency)
	var offWG sync.WaitGroup
	for _, actor := range actors {
		select {
		case <-ctx.Done():
			offWG.Wait()
			return
		case sem <- struct{}{}:
		}
		offWG.Go(func() {
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					e.logger.ErrorContext(ctx, "panic recovered during operating-mode shutdown",
						"terminal", actor.cfg.Name, "panic", r, "stack", string(debug.Stack()))
				}
			}()
			for _, addr := range actor.addrs {
				if ctx.Err() != nil {
					return
				}
				devCtx, devCancel := context.WithTimeout(ctx, offlineShutdownPerDev)
				_, _, err := actor.SendRecord(devCtx, addr+modeCmd)
				devCancel()
				if err != nil {
					e.logger.WarnContext(ctx, "failed to switch terminal operating mode on shutdown",
						"terminal", actor.cfg.Name, "addr", addr, "err", err)
					return
				}
			}
		})
	}
	offWG.Wait()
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
	if len(raw) >= HeaderLen {
		seq = binary.BigEndian.Uint16(raw[0:2])
		btype = binary.BigEndian.Uint16(raw[2:4])
	}
	hook(dir, peer, btype, seq, raw)
}

func (e *Engine) invokeConfigAuditHook(ctx context.Context, terminalID, terminalName, addr, record, ackStr string, sendErr error) {
	e.hookMu.RLock()
	auditHook := e.configAuditHook
	e.hookMu.RUnlock()
	if auditHook == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			e.logger.ErrorContext(ctx, "panic recovered in ConfigAuditHook", "terminal", terminalID, "addr", addr, "panic", r, "stack", string(debug.Stack()))
		}
	}()
	auditHook(terminalID, terminalName, addr, record, ackStr, sendErr)
}

func (e *Engine) sendUDP(dst netip.AddrPort, data []byte) error {
	c := e.conn.Load()
	if c == nil {
		return ErrEngineNotStarted
	}
	e.invokeRawIOHook("tx", dst, data)
	if _, err := c.WriteToUDPAddrPort(data, dst); err != nil {
		return fmt.Errorf("udp write to %s: %w", dst, err)
	}
	return nil
}

func (e *Engine) receiveLoop(ctx context.Context, conn *net.UDPConn) {
	buf := make([]byte, udpReadBufSize)
	for {
		n, addrPort, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			e.logger.ErrorContext(ctx, "UDP read error", "err", err)
			continue
		}
		e.dispatchDatagram(ctx, addrPort, buf[:n])
	}
}

func (e *Engine) acquireRXPayloadBuf() *[MaxPacketLen]byte {
	if b, ok := e.rxPool.Get().(*[MaxPacketLen]byte); ok {
		return b
	}
	return new([MaxPacketLen]byte)
}

func (e *Engine) releaseRXPayloadBuf(b *[MaxPacketLen]byte) {
	if b != nil {
		e.rxPool.Put(b)
	}
}

func (e *Engine) dispatchDatagram(ctx context.Context, addrPort netip.AddrPort, raw []byte) {
	defer func() {
		if r := recover(); r != nil {
			e.logger.ErrorContext(ctx, "panic recovered in UDP dispatch", "from", addrPort.String(), "panic", r, "stack", string(debug.Stack()))
		}
	}()
	e.invokeRawIOHook("rx", addrPort, raw)
	rxBuf := e.acquireRXPayloadBuf()
	pkt, err := DecodeTo(rxBuf[:0], raw)
	if err != nil {
		e.releaseRXPayloadBuf(rxBuf)
		e.logger.WarnContext(ctx, "dropping malformed UDP packet", "from", addrPort.String(), "len", len(raw), "err", err)
		return
	}
	ip := addrPort.Addr().Unmap()
	e.actorsMu.RLock()
	actor, ok := e.byIP[ip]
	e.actorsMu.RUnlock()
	if !ok {
		e.releaseRXPayloadBuf(rxBuf)
		e.logger.WarnContext(ctx, "ignoring UDP packet from unconfigured IP", "from", addrPort.String(), "type", pkt.Type)
		return
	}
	select {
	case actor.inCh <- inboundDatagram{from: addrPort, pkt: pkt, rxPool: rxBuf}:
	default:
		e.releaseRXPayloadBuf(rxBuf)
		e.droppedPackets.Add(1)
		e.logger.WarnContext(ctx, "terminal inbound queue full, dropping packet", "terminal", actor.cfg.Name, "seq", pkt.Seq)
	}
}

// IsDSTExtended reports whether termprotoAddr expects the 23-byte extended DST
// parameter record ("<addr> >3E01MMDD00HHMM±HHMM") rather than the 14-byte legacy format.
func (e *Engine) IsDSTExtended(termprotoAddr string) bool {
	e.actorsMu.RLock()
	actor, ok := e.byAddr[termprotoAddr]
	e.actorsMu.RUnlock()
	if ok {
		return actor.isDSTExtended()
	}
	return true
}

// ControllerKey returns the physical controller IP owning termprotoAddr, allowing
// callers to group sub-terminal batches onto a single sequential worker per IP.
func (e *Engine) ControllerKey(termprotoAddr string) string {
	e.actorsMu.RLock()
	actor, ok := e.byAddr[termprotoAddr]
	e.actorsMu.RUnlock()
	if ok {
		return actor.cfg.IP
	}
	return termprotoAddr
}

// SendRecord routes a TermProto record (prefixed with 2-byte TermProto address) to its terminal actor.
func (e *Engine) SendRecord(ctx context.Context, termprotoAddr string, record string) (uint16, string, error) {
	e.actorsMu.RLock()
	actor, ok := e.byAddr[termprotoAddr]
	e.actorsMu.RUnlock()
	if !ok {
		return 0, "", fmt.Errorf("%w: address %q", ErrUnknownTerminal, termprotoAddr)
	}
	status, dialog, err := actor.SendRecord(ctx, record)
	ackStr := "ok"
	if err != nil {
		ackStr = "error"
	} else if !IsAckOK(status) {
		ackStr = fmt.Sprintf("nack:0x%04x", status)
	}
	e.invokeConfigAuditHook(ctx, actor.cfg.TerminalID(), actor.cfg.Name, termprotoAddr, record, ackStr, err)
	return status, dialog, err
}

// ResetTerminal sends a 4-byte BlockReset (0x0003, Seq=0) to the physical
// controller owning termprotoAddr so it initiates a fresh ConfigRequest ->
// ConfigData re-handshake and resets its session sequence counter.
func (e *Engine) ResetTerminal(ctx context.Context, termprotoAddr string) error {
	e.actorsMu.RLock()
	actor, ok := e.byAddr[termprotoAddr]
	e.actorsMu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: address %q", ErrUnknownTerminal, termprotoAddr)
	}
	return actor.SendReset(ctx)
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
