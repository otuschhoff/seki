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
	udpReadBufSize        = 2048
	offlineShutdownPerDev = 3 * time.Second
)

// Engine manages the UDP :30464 socket and one actor goroutine per configured terminal.
type Engine struct {
	cfg    config.Config
	logger *slog.Logger
	onBook BookingSink

	conn *net.UDPConn

	byIP   map[netip.Addr]*terminalActor
	byAddr map[string]*terminalActor // 2-byte TermProto address ("@@", "A@", "CA", ...)
	actors []*terminalActor

	wg             sync.WaitGroup
	cancel         context.CancelFunc
	stopped        atomic.Bool
	droppedPackets atomic.Uint64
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
		cfg:    cfg,
		logger: logger.With("component", "TermProto"),
		onBook: onBook,
		byIP:   make(map[netip.Addr]*terminalActor),
		byAddr: make(map[string]*terminalActor),
	}

	loc := cfg.Location()
	for _, tc := range cfg.Terminals {
		if tc.Disabled {
			continue
		}
		ip, err := netip.ParseAddr(tc.IP)
		if err != nil {
			return nil, fmt.Errorf("terminal %s invalid IP %q: %w", tc.Name, tc.IP, err)
		}
		addrSet := map[string]struct{}{tc.TermProtoAddress(): {}}
		if tc.DeviceRangeEnd >= tc.DeviceRangeStart {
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
			srvIP,
			loc,
			uint32(cfg.Timings.ConfigPollTimeout),
			ackTO,
			cfg.Timings.MaxRetries,
			aliveTO,
			cfg.ReadOnly,
			e.sendUDP,
			onBook,
			e.logger,
		)
		e.byIP[ip] = actor
		for _, subAddr := range ctrlAddrs {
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

	for _, actor := range e.actors {
		a := actor
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			a.run(runCtx)
		}()
	}

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.receiveLoop(runCtx)
	}()

	e.logger.Info("TermProto UDP engine listening", "addr", conn.LocalAddr().String(), "terminals", len(e.actors), "read_only", e.cfg.ReadOnly)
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
		e.logger.Info("sending shutdown operating mode to terminals", "mode", e.cfg.ShutdownMode, "cmd", strings.TrimSpace(modeCmd), "controllers", len(e.actors))
		var offWG sync.WaitGroup
		for _, actor := range e.actors {
			a := actor
			offWG.Add(1)
			go func() {
				defer offWG.Done()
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

func (e *Engine) sendUDP(dst netip.AddrPort, data []byte) error {
	if e.conn == nil {
		return errors.New("TermProto: UDP socket not started")
	}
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
	pkt, err := Decode(raw)
	if err != nil {
		e.logger.Warn("dropping malformed UDP packet", "from", addrPort.String(), "len", len(raw), "err", err)
		return
	}
	ip := addrPort.Addr().Unmap()
	actor, ok := e.byIP[ip]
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
	if actor, ok := e.byAddr[TermProtoAddr]; ok {
		return actor.isDSTExtended()
	}
	return true
}

// ControllerKey returns the physical controller IP owning TermProtoAddr, allowing
// callers to group sub-terminal batches onto a single sequential worker per IP.
func (e *Engine) ControllerKey(TermProtoAddr string) string {
	if actor, ok := e.byAddr[TermProtoAddr]; ok {
		return actor.cfg.IP
	}
	return TermProtoAddr
}

// SendRecord routes a TermProto record (prefixed with 2-byte TermProto address) to its terminal actor.
func (e *Engine) SendRecord(ctx context.Context, TermProtoAddr string, record string) (uint16, string, error) {
	actor, ok := e.byAddr[TermProtoAddr]
	if !ok {
		return 0, "", fmt.Errorf("%w: address %q", ErrUnknownTerminal, TermProtoAddr)
	}
	return actor.SendRecord(ctx, record)
}

// Addresses returns all routable 2-byte TermProto addresses (primary controllers
// plus RS-485 sub-terminals in DeviceRangeStart..DeviceRangeEnd), sorted.
func (e *Engine) Addresses() []string {
	addrs := make([]string, 0, len(e.byAddr))
	for addr := range e.byAddr {
		addrs = append(addrs, addr)
	}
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
	out := make([]TerminalHealth, 0, len(e.actors))
	for _, a := range e.actors {
		out = append(out, a.health(now))
	}
	return out
}
