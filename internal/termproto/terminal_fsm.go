package TermProto

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"github.com/otuschhoff/seki/internal/charset"
	"github.com/otuschhoff/seki/internal/config"
)

// BookingEvent represents a live record received from a terminal via DataEight.
type BookingEvent struct {
	ReceivedAt time.Time
	TerminalIP string
	TerminalID string
	GID        int
	DID        int
	Seq        uint16
	Record     string
}

// TerminalHealth is a thread-safe snapshot of one terminal's runtime state.
type TerminalHealth struct {
	Name          string    `json:"name"`
	TerminalID    string    `json:"terminal_id"`
	IP            string    `json:"ip"`
	Configured    bool      `json:"configured"`
	Online        bool      `json:"online"`
	LastSeen      time.Time `json:"last_seen"`
	LastRecvSeq   uint16    `json:"last_recv_seq"`
	LastSentSeq   uint16    `json:"last_sent_seq"`
	PacketsIn     uint64    `json:"packets_in"`
	PacketsOut    uint64    `json:"packets_out"`
	Retransmits   uint64    `json:"retransmits"`
	BookingsTotal uint64    `json:"bookings_total"`
}

// BookingSink persists/forwards an inbound terminal booking BEFORE the engine
// sends DataEightAck back to the hardware terminal (crash-safe at-least-once).
type BookingSink func(ctx context.Context, ev BookingEvent) error

type sendRequest struct {
	record string
	respCh chan sendResult
}

type sendResult struct {
	ackStatus    uint16
	dialogAnswer string
	err          error
}

type inboundDatagram struct {
	from netip.AddrPort
	pkt  Packet
}

// terminalActor owns all mutable state for a single physical terminal.
type terminalActor struct {
	cfg        config.TerminalConfig
	serverIP   [4]byte
	pollTO     uint32
	ackTimeout time.Duration
	maxRetries int
	aliveTO    time.Duration
	readOnly   bool

	sendUDP func(dst netip.AddrPort, data []byte) error
	onBook  BookingSink
	logger  *slog.Logger

	inCh   chan inboundDatagram
	sendCh chan sendRequest

	mu          sync.RWMutex
	configured  bool
	lastSeen    time.Time
	lastRecvSeq uint16
	lastSentSeq uint16
	peerPort    uint16
	packetsIn   uint64
	packetsOut  uint64
	retransmits uint64
	bookings    uint64
}

func newTerminalActor(
	cfg config.TerminalConfig,
	serverIP [4]byte,
	pollTO uint32,
	ackTimeout time.Duration,
	maxRetries int,
	aliveTO time.Duration,
	readOnly bool,
	sendUDP func(netip.AddrPort, []byte) error,
	onBook BookingSink,
	logger *slog.Logger,
) *terminalActor {
	return &terminalActor{
		cfg:        cfg,
		serverIP:   serverIP,
		pollTO:     pollTO,
		ackTimeout: ackTimeout,
		maxRetries: maxRetries,
		aliveTO:    aliveTO,
		readOnly:   readOnly,
		sendUDP:    sendUDP,
		onBook:     onBook,
		logger:     logger.With("terminal", cfg.Name, "ip", cfg.IP, "tid", cfg.TerminalID()),
		inCh:       make(chan inboundDatagram, 64),
		sendCh:     make(chan sendRequest, 32),
		peerPort:   uint16(cfg.Port),
	}
}

func (a *terminalActor) health(now time.Time) TerminalHealth {
	a.mu.RLock()
	defer a.mu.RUnlock()
	online := !a.lastSeen.IsZero() && now.Sub(a.lastSeen) <= a.aliveTO
	return TerminalHealth{
		Name:          a.cfg.Name,
		TerminalID:    a.cfg.TerminalID(),
		IP:            a.cfg.IP,
		Configured:    a.configured,
		Online:        online,
		LastSeen:      a.lastSeen,
		LastRecvSeq:   a.lastRecvSeq,
		LastSentSeq:   a.lastSentSeq,
		PacketsIn:     a.packetsIn,
		PacketsOut:    a.packetsOut,
		Retransmits:   a.retransmits,
		BookingsTotal: a.bookings,
	}
}

func (a *terminalActor) peerAddr() netip.AddrPort {
	addr := netip.MustParseAddr(a.cfg.IP)
	a.mu.RLock()
	port := a.peerPort
	a.mu.RUnlock()
	if port == 0 {
		port = uint16(a.cfg.Port)
	}
	return netip.AddrPortFrom(addr, port)
}

func (a *terminalActor) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case d := <-a.inCh:
			a.handleInbound(ctx, d)
		case req := <-a.sendCh:
			res := a.sendRecordWithRetry(ctx, req.record)
			req.respCh <- res
		}
	}
}

func (a *terminalActor) handleInbound(ctx context.Context, d inboundDatagram) {
	a.mu.Lock()
	a.lastSeen = time.Now().UTC()
	a.packetsIn++
	if d.from.Port() != 0 {
		a.peerPort = d.from.Port()
	}
	a.mu.Unlock()

	switch d.pkt.Type {
	case BlockConfigRequest:
		a.sendConfigData(d.from)
	case BlockDataEight:
		a.handleDataEight(ctx, d.from, d.pkt)
	case BlockDataAck:
		// Unexpected/late DataAck outside active sendRecordWithRetry; ignore safely.
		a.logger.Debug("ignoring unsolicited DataAck", "seq", d.pkt.Seq, "status", d.pkt.AckStatus)
	default:
		a.logger.Debug("unhandled inbound block type", "type", d.pkt.Type, "seq", d.pkt.Seq)
	}
}

func (a *terminalActor) sendConfigData(dst netip.AddrPort) {
	pkt := Packet{
		Seq:  0,
		Type: BlockConfigData,
		Config: &ConfigData{
			ServerIP:         a.serverIP,
			GroupID:          uint32(a.cfg.GID),
			DeviceRangeStart: uint32(a.cfg.DeviceRangeStart),
			DeviceRangeEnd:   uint32(a.cfg.DeviceRangeEnd),
			BPS:              uint32(a.cfg.BPS),
			Mode:             uint32(a.cfg.Mode),
			InterfaceType:    uint32(a.cfg.Type),
			Flags:            uint32(a.cfg.Flags),
			PollTimeout:      a.pollTO,
		},
	}
	raw, err := Encode(pkt)
	if err != nil {
		a.logger.Error("encode ConfigData failed", "err", err)
		return
	}
	if err := a.sendUDP(dst, raw); err != nil {
		a.logger.Error("send ConfigData failed", "err", err)
		return
	}
	a.mu.Lock()
	a.configured = true
	a.packetsOut++
	a.mu.Unlock()
	a.logger.Info("sent ConfigData", "dst", dst.String())
}

func (a *terminalActor) handleDataEight(ctx context.Context, dst netip.AddrPort, pkt Packet) {
	if !pkt.HasPayload {
		// Pure Status heartbeat -> reply with LivePulse echoing Seq.
		lp, err := Encode(Packet{Seq: pkt.Seq, Type: BlockLivePulse})
		if err != nil {
			a.logger.Error("encode LivePulse failed", "err", err)
			return
		}
		if err := a.sendUDP(dst, lp); err != nil {
			a.logger.Error("send LivePulse failed", "err", err)
			return
		}
		a.mu.Lock()
		a.configured = true
		a.packetsOut++
		a.mu.Unlock()
		return
	}

	// Booking / DataEight payload: check duplicate sequence before forwarding.
	a.mu.RLock()
	dup := pkt.Seq != 0 && pkt.Seq == a.lastRecvSeq
	a.mu.RUnlock()

	if !dup {
		gid, did, ok := pkt.GroupAndDeviceID()
		if !ok {
			gid, did = a.cfg.GID, a.cfg.DID
		}
		ev := BookingEvent{
			ReceivedAt: time.Now().UTC(),
			TerminalIP: a.cfg.IP,
			TerminalID: a.cfg.TerminalID(),
			GID:        gid,
			DID:        did,
			Seq:        pkt.Seq,
			Record:     pkt.PayloadString(a.cfg.Encoding),
		}
		if a.onBook != nil {
			// Persist/spool BEFORE ACK so crashes never drop a swipe.
			if err := a.onBook(ctx, ev); err != nil {
				a.logger.Error("booking sink failed; withholding DataEightAck for terminal retry", "seq", pkt.Seq, "err", err)
				return
			}
		}
		a.mu.Lock()
		a.lastRecvSeq = pkt.Seq
		a.bookings++
		a.mu.Unlock()
	}

	ack, err := Encode(Packet{Seq: pkt.Seq, Type: BlockDataEightAck})
	if err != nil {
		a.logger.Error("encode DataEightAck failed", "err", err)
		return
	}
	if err := a.sendUDP(dst, ack); err != nil {
		a.logger.Error("send DataEightAck failed", "err", err)
		return
	}
	a.mu.Lock()
	a.configured = true
	a.packetsOut++
	a.mu.Unlock()
}

func (a *terminalActor) sendRecordWithRetry(ctx context.Context, record string) sendResult {
	if a.readOnly {
		a.logger.Warn("read-only mode: suppressed outbound terminal record", "record", record)
		return sendResult{ackStatus: 0, dialogAnswer: "DRY_RUN"}
	}

	a.mu.Lock()
	seq := NextSeq(a.lastSentSeq)
	a.lastSentSeq = seq
	lastRecv := a.lastRecvSeq
	a.mu.Unlock()

	payload := charset.Encode(record, a.cfg.Encoding)
	pkt := Packet{
		Seq:         seq,
		Type:        BlockDataEleven,
		LastRecvSeq: lastRecv,
		DeviceID:    uint16(a.cfg.DID),
		HasPayload:  true,
		RawPayload:  payload,
	}
	raw, err := Encode(pkt)
	if err != nil {
		return sendResult{err: err}
	}

	dst := a.peerAddr()
	for attempt := 0; attempt <= a.maxRetries; attempt++ {
		if attempt > 0 {
			a.mu.Lock()
			a.retransmits++
			a.mu.Unlock()
		}
		if err := a.sendUDP(dst, raw); err != nil {
			return sendResult{err: fmt.Errorf("udp send to %s: %w", dst, err)}
		}
		a.mu.Lock()
		a.packetsOut++
		a.mu.Unlock()

		timer := time.NewTimer(a.ackTimeout)
		ackRes, gotAck, err := a.waitForDataAck(ctx, timer, seq)
		timer.Stop()
		if err != nil {
			return sendResult{err: err}
		}
		if gotAck {
			return ackRes
		}
		a.logger.Warn("DataEleven ACK timeout, retrying", "seq", seq, "attempt", attempt+1)
	}
	return sendResult{err: fmt.Errorf("terminal %s (%s) timed out waiting for DataAck seq=%d", a.cfg.Name, a.cfg.IP, seq)}
}

func (a *terminalActor) waitForDataAck(ctx context.Context, timer *time.Timer, expectedSeq uint16) (sendResult, bool, error) {
	for {
		select {
		case <-ctx.Done():
			return sendResult{}, false, ctx.Err()
		case <-timer.C:
			return sendResult{}, false, nil
		case d := <-a.inCh:
			if d.pkt.Type == BlockDataAck && d.pkt.Seq == expectedSeq {
				a.mu.Lock()
				a.lastSeen = time.Now().UTC()
				a.packetsIn++
				a.mu.Unlock()
				return sendResult{
					ackStatus:    d.pkt.AckStatus,
					dialogAnswer: charset.Decode(d.pkt.DialogAnswer, a.cfg.Encoding),
				}, true, nil
			}
			// Keep servicing LivePulse/DataEight/ConfigRequest while waiting for ACK.
			a.handleInbound(ctx, d)
		}
	}
}

// SendRecord synchronously delivers a TermProto record to this terminal.
func (a *terminalActor) SendRecord(ctx context.Context, record string) (uint16, string, error) {
	req := sendRequest{
		record: record,
		respCh: make(chan sendResult, 1),
	}
	select {
	case <-ctx.Done():
		return 0, "", ctx.Err()
	case a.sendCh <- req:
	}
	select {
	case <-ctx.Done():
		return 0, "", ctx.Err()
	case res := <-req.respCh:
		return res.ackStatus, res.dialogAnswer, res.err
	}
}

// SendReset sends a 4-byte BlockReset packet to the terminal.
func (a *terminalActor) SendReset() error {
	if a.readOnly {
		return nil
	}
	raw, err := Encode(Packet{Seq: 0, Type: BlockReset})
	if err != nil {
		return err
	}
	if err := a.sendUDP(a.peerAddr(), raw); err != nil {
		return err
	}
	a.mu.Lock()
	a.packetsOut++
	a.mu.Unlock()
	return nil
}

// ErrUnknownTerminal is returned when a record targets an unconfigured terminal.
var ErrUnknownTerminal = errors.New("TermProto: unknown terminal")
