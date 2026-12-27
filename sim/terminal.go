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

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/charset"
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
	seq          uint16
	configured   bool
	receivedRecs []string
	ackedSwipes  []uint16
	livePulses   int
	wg           sync.WaitGroup
	cancel       context.CancelFunc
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

// Start runs the simulator receive loop.
func (t *Terminal) Start(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	t.wg.Go(func() {
		t.loop(runCtx)
	})
}

// Stop closes the simulated terminal socket.
func (t *Terminal) Stop() error {
	if t.cancel != nil {
		t.cancel()
	}
	err := t.conn.Close()
	t.wg.Wait()
	return err
}

// SendConfigRequest sends a BlockConfigRequest to seki.
func (t *Terminal) SendConfigRequest(version uint16) error {
	raw, err := TermProto.Encode(TermProto.Packet{Seq: 0, Type: TermProto.BlockConfigRequest, ConfigVersion: version})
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
	t.seq = TermProto.NextSeq(t.seq)
	seq := t.seq
	t.mu.Unlock()
	raw, err := TermProto.Encode(TermProto.Packet{Seq: seq, Type: TermProto.BlockDataEight, HasPayload: false})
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
	t.seq = TermProto.NextSeq(t.seq)
	seq := t.seq
	t.mu.Unlock()
	raw, err := TermProto.Encode(TermProto.Packet{
		Seq:        seq,
		Type:       TermProto.BlockDataEight,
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

func (t *Terminal) safeHandlePacket(raw []byte, from *net.UDPAddr) {
	defer func() {
		if r := recover(); r != nil {
			t.logger.Error("panic recovered in sim-terminal handler", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	pkt, err := TermProto.Decode(raw)
	if err != nil {
		t.logger.Warn("sim-terminal decode error", "err", err)
		return
	}
	switch pkt.Type {
	case TermProto.BlockConfigData:
		t.mu.Lock()
		t.configured = true
		t.mu.Unlock()
	case TermProto.BlockLivePulse:
		t.mu.Lock()
		t.livePulses++
		t.mu.Unlock()
	case TermProto.BlockDataEightAck:
		t.mu.Lock()
		if len(t.ackedSwipes) >= maxSimHistory {
			copy(t.ackedSwipes, t.ackedSwipes[1:])
			t.ackedSwipes[len(t.ackedSwipes)-1] = pkt.Seq
		} else {
			t.ackedSwipes = append(t.ackedSwipes, pkt.Seq)
		}
		t.mu.Unlock()
	case TermProto.BlockDataEleven, TermProto.BlockDataTwelve:
		rec := pkt.PayloadString(t.enc)
		t.mu.Lock()
		if len(t.receivedRecs) >= maxSimHistory {
			copy(t.receivedRecs, t.receivedRecs[1:])
			t.receivedRecs[len(t.receivedRecs)-1] = rec
		} else {
			t.receivedRecs = append(t.receivedRecs, rec)
		}
		t.mu.Unlock()
		ack, err := TermProto.Encode(TermProto.Packet{Seq: pkt.Seq, Type: TermProto.BlockDataAck, AckStatus: TermProto.AckStatusOK})
		if err == nil {
			if _, werr := t.conn.WriteToUDP(ack, from); werr != nil {
				t.logger.Warn("sim-terminal ACK write failed", "peer", from.String(), "seq", pkt.Seq, "err", werr)
			}
		}
	case TermProto.BlockConfigRequest, TermProto.BlockReset, TermProto.BlockDataEight, TermProto.BlockDataAck,
		TermProto.BlockEncConfigRequest, TermProto.BlockEncDataEight, TermProto.BlockEncDataAck:
		t.logger.Debug("sim-terminal unhandled block", "type", pkt.Type)
	default:
		t.logger.Debug("sim-terminal unknown block", "type", pkt.Type)
	}
}
