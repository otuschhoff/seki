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

	e.logger.InfoContext(ctx, "TermProto UDP engine listening", "addr", conn.LocalAddr().String(), "terminals", activeCount, "read_only", e.cfg.ReadOnly)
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
	// Synchronize with any concurrent ReloadTerminals holding actorsMu so no
	// new actor goroutine calls e.wg.Add(1) after we enter e.wg.Wait().
	e.actorsMu.Lock()
	actorsSnap := append([]*terminalActor(nil), e.actors...)
	e.actorsMu.Unlock()

	if modeCmd, ok := OperatingModeCommand(e.cfg.ShutdownMode); ok && !e.cfg.ReadOnly && e.conn != nil {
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

var rxPayloadPool = sync.Pool{
	New: func() any {
		return new([MaxPacketLen]byte)
	},
}

func acquireRXPayloadBuf() *[MaxPacketLen]byte {
	if b, ok := rxPayloadPool.Get().(*[MaxPacketLen]byte); ok {
		return b
	}
	return new([MaxPacketLen]byte)
}

func releaseRXPayloadBuf(b *[MaxPacketLen]byte) {
	if b != nil {
		rxPayloadPool.Put(b)
	}
}

func (e *Engine) dispatchDatagram(addrPort netip.AddrPort, raw []byte) {
	defer func() {
		if r := recover(); r != nil {
			e.logger.Error("panic recovered in UDP dispatch", "from", addrPort.String(), "panic", r, "stack", string(debug.Stack()))
		}
	}()
	e.invokeRawIOHook("rx", addrPort, raw)
	rxBuf := acquireRXPayloadBuf()
	pkt, err := DecodeTo(rxBuf[:0], raw)
	if err != nil {
		releaseRXPayloadBuf(rxBuf)
		e.logger.Warn("dropping malformed UDP packet", "from", addrPort.String(), "len", len(raw), "err", err)
		return
	}
	ip := addrPort.Addr().Unmap()
	e.actorsMu.RLock()
	actor, ok := e.byIP[ip]
	e.actorsMu.RUnlock()
	if !ok {
		releaseRXPayloadBuf(rxBuf)
		e.logger.Warn("ignoring UDP packet from unconfigured IP", "from", addrPort.String(), "type", pkt.Type)
		return
	}
	select {
	case actor.inCh <- inboundDatagram{from: addrPort, pkt: pkt, rxPool: rxBuf}:
	default:
		releaseRXPayloadBuf(rxBuf)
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
