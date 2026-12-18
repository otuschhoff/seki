package TermProto

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/otuschhoff/seki/internal/config"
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

	wg     sync.WaitGroup
	cancel context.CancelFunc
}

// NewEngine creates a TermProto UDP Engine for all enabled terminals in cfg.
func NewEngine(cfg config.Config, onBook BookingSink, logger *slog.Logger) (*Engine, error) {
	if logger == nil {
		logger = slog.Default()
	}
	ackTO, err := cfg.AckTimeoutDuration()
	if err != nil {
		return nil, err
	}
	aliveTO, err := cfg.AliveTimeoutDuration()
	if err != nil {
		return nil, err
	}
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

	for _, tc := range cfg.Terminals {
		if tc.Disabled {
			continue
		}
		ip, err := netip.ParseAddr(tc.IP)
		if err != nil {
			return nil, fmt.Errorf("terminal %s invalid IP %q: %w", tc.Name, tc.IP, err)
		}
		actor := newTerminalActor(
			tc,
			srvIP,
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
		e.byAddr[tc.TermProtoAddress()] = actor
		e.actors = append(e.actors, actor)
	}
	return e, nil
}

// Start binds the UDP socket and launches the receiver + per-terminal actor goroutines.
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

	runCtx, cancel := context.WithCancel(ctx)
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

// Stop gracefully switches terminals to Offline mode (if configured) and closes the socket.
func (e *Engine) Stop(ctx context.Context) error {
	if e.cfg.ShutdownMode == "Offline" && !e.cfg.ReadOnly && e.conn != nil {
		e.logger.Info("sending Offline operating mode to terminals before shutdown")
		for _, a := range e.actors {
			cmd := a.cfg.TermProtoAddress() + " >0" // TermProto switch to Offline operating mode
			if _, _, err := a.SendRecord(ctx, cmd); err != nil {
				e.logger.Warn("failed to switch terminal offline on shutdown", "terminal", a.cfg.Name, "err", err)
			}
		}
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
	buf := make([]byte, 2048)
	for {
		n, addrPort, err := e.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			e.logger.Error("UDP read error", "err", err)
			continue
		}
		pkt, err := Decode(buf[:n])
		if err != nil {
			e.logger.Warn("dropping malformed UDP packet", "from", addrPort.String(), "len", n, "err", err)
			continue
		}
		ip := addrPort.Addr().Unmap()
		actor, ok := e.byIP[ip]
		if !ok {
			e.logger.Warn("ignoring UDP packet from unconfigured IP", "from", addrPort.String(), "type", pkt.Type)
			continue
		}
		select {
		case actor.inCh <- inboundDatagram{from: addrPort, pkt: pkt}:
		default:
			e.logger.Warn("terminal inbound queue full, dropping packet", "terminal", actor.cfg.Name, "seq", pkt.Seq)
		}
	}
}

// SendRecord routes a TermProto record (prefixed with 2-byte TermProto address) to its terminal actor.
func (e *Engine) SendRecord(ctx context.Context, TermProtoAddr string, record string) (uint16, string, error) {
	actor, ok := e.byAddr[TermProtoAddr]
	if !ok {
		return 0, "", fmt.Errorf("%w: address %q", ErrUnknownTerminal, TermProtoAddr)
	}
	return actor.SendRecord(ctx, record)
}

// SendToGIDDID routes a record by numeric GID/DID.
func (e *Engine) SendToGIDDID(ctx context.Context, gid, did int, record string) (uint16, string, error) {
	addr := string([]byte{byte(64 + gid), byte(64 + did)})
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
