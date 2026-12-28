// Package sim provides a lightweight UDP TermProto terminal simulator for offline
// end-to-end verification of seki without touching physical door hardware.
package sim

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime/debug"
	"sync"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/termproto"
)

const (
	simUDPReadBufSize = 2048
	maxSimHistory     = 1000
)

// Terminal simulates a TermProto-compatible UDP terminal.
type Terminal struct {
	serverAddr *net.UDPAddr
	conn       *net.UDPConn
	enc        charset.Encoding
	logger     *slog.Logger

	mu           sync.Mutex
	started      bool
	stopped      bool
	seq          uint16
	configured   bool
	receivedRecs []string
	ackedSwipes  []uint16
	livePulses   int
	wg           sync.WaitGroup
	cancel       context.CancelFunc
}

// LocalAddr returns the simulator's bound local UDP address.
func (t *Terminal) LocalAddr() net.Addr {
	return t.conn.LocalAddr()
}

// NewTerminal creates a simulated terminal bound to listenAddr (e.g. "127.0.0.1:0")
// talking to serverAddr.
func NewTerminal(listenAddr, serverAddr string, logger *slog.Logger) (*Terminal, error) {
	if logger == nil {
		logger = slog.Default()
	}
	laddr, err := net.ResolveUDPAddr("udp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("resolve listen addr %q: %w", listenAddr, err)
	}
	saddr, err := net.ResolveUDPAddr("udp", serverAddr)
	if err != nil {
		return nil, fmt.Errorf("resolve server addr %q: %w", serverAddr, err)
	}
	conn, err := net.ListenUDP("udp", laddr)
	if err != nil {
		return nil, fmt.Errorf("listen udp %q: %w", listenAddr, err)
	}
	return &Terminal{
		serverAddr: saddr,
		conn:       conn,
		enc:        charset.ISO88591,
		logger:     logger.With("component", "sim-terminal"),
	}, nil
}

// Start runs the simulator receive loop until Stop is called. Calling Start
// more than once or after Stop is a no-op.
func (t *Terminal) Start(ctx context.Context) {
	t.mu.Lock()
	if t.started || t.stopped {
		t.mu.Unlock()
		return
	}
	t.started = true
	runCtx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	// Call wg.Go while holding t.mu so concurrent Stop() cannot race wg.Wait()
	// against wg.Add(1) before the goroutine is registered.
	t.wg.Go(func() {
		t.loop(runCtx)
	})
	t.mu.Unlock()
}

// Stop closes the simulated terminal socket and waits for its receive loop to
// exit. Calling Stop multiple times is safe and idempotent.
func (t *Terminal) Stop() error {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return nil
	}
	t.stopped = true
	cancel := t.cancel
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	err := t.conn.Close()
	t.wg.Wait()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// SendConfigRequest sends a BlockConfigRequest to seki.
func (t *Terminal) SendConfigRequest(version uint16) error {
	raw, err := termproto.Encode(termproto.Packet{Seq: 0, Type: termproto.BlockConfigRequest, ConfigVersion: version})
	if err != nil {
		return fmt.Errorf("encode ConfigRequest: %w", err)
	}
	if _, err := t.conn.WriteToUDP(raw, t.serverAddr); err != nil {
		return fmt.Errorf("send ConfigRequest: %w", err)
	}
	return nil
}

// SendStatus sends a 68-byte Status heartbeat (expects LivePulse).
func (t *Terminal) SendStatus() error {
	t.mu.Lock()
	t.seq = termproto.NextSeq(t.seq)
	seq := t.seq
	t.mu.Unlock()
	raw, err := termproto.Encode(termproto.Packet{Seq: seq, Type: termproto.BlockDataEight, HasPayload: false})
	if err != nil {
		return fmt.Errorf("encode Status: %w", err)
	}
	if _, err := t.conn.WriteToUDP(raw, t.serverAddr); err != nil {
		return fmt.Errorf("send Status: %w", err)
	}
	return nil
}

// SendBooking sends a DataEight booking record (expects DataEightAck).
func (t *Terminal) SendBooking(record string) (uint16, error) {
	t.mu.Lock()
	t.seq = termproto.NextSeq(t.seq)
	seq := t.seq
	t.mu.Unlock()
	raw, err := termproto.Encode(termproto.Packet{
		Seq:        seq,
		Type:       termproto.BlockDataEight,
		HasPayload: true,
		RawPayload: charset.Encode(record, t.enc),
	})
	if err != nil {
		return 0, fmt.Errorf("encode DataEight booking: %w", err)
	}
	if _, err := t.conn.WriteToUDP(raw, t.serverAddr); err != nil {
		return seq, fmt.Errorf("send DataEight booking: %w", err)
	}
	return seq, nil
}

// Snapshot returns a copy of all records received via DataEleven/DataTwelve and ACK stats.
func (t *Terminal) Snapshot() (bool, []string, []uint16, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	recs := append([]string(nil), t.receivedRecs...)
	acks := append([]uint16(nil), t.ackedSwipes...)
	return t.configured, recs, acks, t.livePulses
}

func (t *Terminal) loop(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			t.logger.ErrorContext(ctx, "panic recovered in sim-terminal receive loop", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	buf := make([]byte, simUDPReadBufSize)
	for {
		n, from, err := t.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		t.safeHandlePacket(buf[:n], from)
	}
}

func appendBounded[T any](s []T, val T, limit int) []T {
	if len(s) >= limit {
		copy(s, s[1:])
		s[len(s)-1] = val
		return s
	}
	return append(s, val)
}

func (t *Terminal) safeHandlePacket(raw []byte, from *net.UDPAddr) {
	defer func() {
		if r := recover(); r != nil {
			t.logger.Error("panic recovered in sim-terminal handler", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	pkt, err := termproto.Decode(raw)
	if err != nil {
		t.logger.Warn("sim-terminal decode error", "err", err)
		return
	}
	switch pkt.Type {
	case termproto.BlockConfigData:
		t.mu.Lock()
		t.configured = true
		t.mu.Unlock()
	case termproto.BlockLivePulse:
		t.mu.Lock()
		t.livePulses++
		t.mu.Unlock()
	case termproto.BlockDataEightAck:
		t.mu.Lock()
		t.ackedSwipes = appendBounded(t.ackedSwipes, pkt.Seq, maxSimHistory)
		t.mu.Unlock()
	case termproto.BlockDataEleven, termproto.BlockDataTwelve:
		rec := pkt.PayloadString(t.enc)
		t.mu.Lock()
		t.receivedRecs = appendBounded(t.receivedRecs, rec, maxSimHistory)
		t.mu.Unlock()
		ack, err := termproto.Encode(termproto.Packet{Seq: pkt.Seq, Type: termproto.BlockDataAck, AckStatus: termproto.AckStatusOK})
		if err == nil {
			if _, werr := t.conn.WriteToUDP(ack, from); werr != nil {
				t.logger.Warn("sim-terminal ACK write failed", "peer", from.String(), "seq", pkt.Seq, "err", werr)
			}
		}
	case termproto.BlockConfigRequest, termproto.BlockReset, termproto.BlockDataEight, termproto.BlockDataAck,
		termproto.BlockEncConfigRequest, termproto.BlockEncDataEight, termproto.BlockEncDataAck:
		t.logger.Debug("sim-terminal unhandled block", "type", pkt.Type)
	default:
		t.logger.Debug("sim-terminal unknown block", "type", pkt.Type)
	}
}
