package termproto

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
)

const (
	actorInQueueCap    = 64
	actorSendQueueCap  = 32
	actorResetQueueCap = 4
	actorAutoReplyCap  = 16
	recordTypeIdx      = 3    // index of record type in "<addr>0<type>..." DataEight payload
	svPrefix           = "SV" // firmware status record prefix ("<addr>0SV1YYMMDDHHMM<prog>...")
	svProgramOffset    = 16   // start offset of firmware program number in SV status records
	svProgramMinLen    = 4    // minimum program number length following svProgramOffset
	timeRequestMinLen  = 5    // minimum length of "<addr>0U8"
	readOnlyPrefixLen  = 4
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
	Name                string    `json:"name"`
	TerminalID          string    `json:"terminal_id"`
	IP                  string    `json:"ip"`
	Configured          bool      `json:"configured"`
	Online              bool      `json:"online"`
	ObservedProgram     string    `json:"observed_program,omitempty"`
	LastSeen            time.Time `json:"last_seen"`
	LastRecvSeq         uint16    `json:"last_recv_seq"`
	LastSentSeq         uint16    `json:"last_sent_seq"`
	PacketsIn           uint64    `json:"packets_in"`
	PacketsOut          uint64    `json:"packets_out"`
	Retransmits         uint64    `json:"retransmits"`
	BookingsTotal       uint64    `json:"bookings_total"`
	Nacks               uint64    `json:"nacks,omitempty"`
	ConfigRequests      uint64    `json:"config_requests,omitempty"`
	ConsecutiveTimeouts uint64    `json:"consecutive_timeouts,omitempty"`
	LastAckRTTMs        int64     `json:"last_ack_rtt_ms,omitempty"`
}

// BookingSink persists/forwards an inbound terminal booking BEFORE the engine
// sends DataEightAck back to the hardware terminal (crash-safe at-least-once).
type BookingSink func(ctx context.Context, ev BookingEvent) error

// sendRequest avoids embedding [context.Context] directly (passing Done/Err
// accessors instead) while preserving full per-caller cancellation semantics.
type sendRequest struct {
	done   <-chan struct{}
	errFn  func() error
	record string
	respCh chan sendResult
}

type sendResult struct {
	ackStatus    uint16
	dialogAnswer string
	err          error
}

type inboundDatagram struct {
	from   netip.AddrPort
	pkt    Packet
	rxPool *[MaxPacketLen]byte
}

// terminalActor owns all mutable state for a single physical terminal controller
// (and any RS-485 sub-terminals multiplexed behind its IP).
type terminalActor struct {
	cfg        config.TerminalConfig
	addrs      []string // sorted 2-byte TermProto addresses owned by this controller
	peerIP     netip.Addr
	serverIP   [4]byte
	loc        *time.Location
	pollTO     uint32
	ackTimeout time.Duration
	maxRetries int
	aliveTO    time.Duration
	readOnly   atomic.Bool

	sendUDP   func(dst netip.AddrPort, data []byte) error
	releaseRX func(*[MaxPacketLen]byte)
	onBook    BookingSink
	logger    *slog.Logger

	inCh        chan inboundDatagram
	sendCh      chan sendRequest
	resetCh     chan chan error // serialized BlockReset (0x0003) requests
	autoReplyCh chan string     // internal queue for asynchronous protocol replies (e.g. U8 -> U1)
	doneCh      chan struct{}
	txBuf       [MaxPacketLen]byte // owned by actor goroutine for inbound replies (LivePulse/DataEightAck/ConfigData)
	cmdBuf      [MaxPacketLen]byte // owned by actor goroutine for outbound DataEleven retries (never aliases txBuf)

	mu              sync.RWMutex
	configured      bool
	lastSeen        time.Time
	lastRecvSeq     uint16
	lastSentSeq     uint16
	peerPort        uint16
	observedProgram string // firmware program number extracted from inbound "<addr>0SV1..." records

	packetsIn           atomic.Uint64
	packetsOut          atomic.Uint64
	retransmits         atomic.Uint64
	bookings            atomic.Uint64
	nacks               atomic.Uint64
	configRequests      atomic.Uint64
	consecutiveTimeouts atomic.Uint64
	lastAckRTTMs        atomic.Int64
}

func newTerminalActor(
	cfg config.TerminalConfig,
	addrs []string,
	peerIP netip.Addr,
	serverIP [4]byte,
	loc *time.Location,
	pollTO uint32,
	ackTimeout time.Duration,
	maxRetries int,
	aliveTO time.Duration,
	readOnly bool,
	sendUDP func(netip.AddrPort, []byte) error,
	releaseRX func(*[MaxPacketLen]byte),
	onBook BookingSink,
	logger *slog.Logger,
) *terminalActor {
	if loc == nil {
		loc = time.Local
	}
	a := &terminalActor{
		cfg:         cfg,
		addrs:       addrs,
		peerIP:      peerIP,
		serverIP:    serverIP,
		loc:         loc,
		pollTO:      pollTO,
		ackTimeout:  ackTimeout,
		maxRetries:  maxRetries,
		aliveTO:     aliveTO,
		sendUDP:     sendUDP,
		releaseRX:   releaseRX,
		onBook:      onBook,
		logger:      logger.With("terminal", cfg.Name, "ip", cfg.IP, "tid", cfg.TerminalID()),
		inCh:        make(chan inboundDatagram, actorInQueueCap),
		sendCh:      make(chan sendRequest, actorSendQueueCap),
		resetCh:     make(chan chan error, actorResetQueueCap),
		autoReplyCh: make(chan string, actorAutoReplyCap),
		doneCh:      make(chan struct{}),
		peerPort:    clampUint16(cfg.Port),
	}
	a.readOnly.Store(readOnly)
	return a
}

// isDSTExtended reports whether this terminal uses extended 23-byte DST records,
// honoring explicit config first, then dynamically observed SV program numbers,
// then TerminalConfig.IsDSTExtended().
func (a *terminalActor) isDSTExtended() bool {
	if a.cfg.DSTExtended != nil {
		return *a.cfg.DSTExtended
	}
	a.mu.RLock()
	prog := a.observedProgram
	a.mu.RUnlock()
	if prog != "" {
		return !strings.HasPrefix(prog, "660")
	}
	return a.cfg.IsDSTExtended()
}

func (a *terminalActor) health(now time.Time) TerminalHealth {
	a.mu.RLock()
	configured := a.configured
	lastSeen := a.lastSeen
	lastRecvSeq := a.lastRecvSeq
	lastSentSeq := a.lastSentSeq
	observedProgram := a.observedProgram
	a.mu.RUnlock()

	online := !lastSeen.IsZero() && now.Sub(lastSeen) <= a.aliveTO
	return TerminalHealth{
		Name:                a.cfg.Name,
		TerminalID:          a.cfg.TerminalID(),
		IP:                  a.cfg.IP,
		Configured:          configured,
		Online:              online,
		ObservedProgram:     observedProgram,
		LastSeen:            lastSeen,
		LastRecvSeq:         lastRecvSeq,
		LastSentSeq:         lastSentSeq,
		PacketsIn:           a.packetsIn.Load(),
		PacketsOut:          a.packetsOut.Load(),
		Retransmits:         a.retransmits.Load(),
		BookingsTotal:       a.bookings.Load(),
		Nacks:               a.nacks.Load(),
		ConfigRequests:      a.configRequests.Load(),
		ConsecutiveTimeouts: a.consecutiveTimeouts.Load(),
		LastAckRTTMs:        a.lastAckRTTMs.Load(),
	}
}

func (a *terminalActor) peerAddr() netip.AddrPort {
	a.mu.RLock()
	port := a.peerPort
	a.mu.RUnlock()
	if port == 0 {
		port = clampUint16(a.cfg.Port)
	}
	if port == 0 {
		port = config.DefaultUDPPort
	}
	return netip.AddrPortFrom(a.peerIP, port)
}

func (a *terminalActor) putRXBuf(b *[MaxPacketLen]byte) {
	if b != nil && a.releaseRX != nil {
		a.releaseRX(b)
	}
}

func (a *terminalActor) run(ctx context.Context) {
	defer func() {
		for {
			select {
			case d := <-a.inCh:
				a.putRXBuf(d.rxPool)
			default:
				close(a.doneCh)
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case d := <-a.inCh:
			a.safeHandleInbound(ctx, d)
		case req := <-a.sendCh:
			req.respCh <- a.safeSendRecord(ctx, req.done, req.errFn, req.record)
		case respCh := <-a.resetCh:
			respCh <- a.safeSendReset(ctx)
		case autoRec := <-a.autoReplyCh:
			replyCtx, cancel := context.WithTimeout(ctx, a.ackTimeout*time.Duration(a.maxRetries+1))
			res := a.safeSendRecord(ctx, replyCtx.Done(), replyCtx.Err, autoRec)
			cancel()
			if res.err != nil {
				a.logger.WarnContext(ctx, "failed sending automatic protocol reply", "err", res.err)
			}
		}
	}
}

func (a *terminalActor) safeHandleInbound(ctx context.Context, d inboundDatagram) {
	defer a.putRXBuf(d.rxPool)
	defer func() {
		if r := recover(); r != nil {
			a.logger.ErrorContext(ctx, "panic recovered handling inbound datagram", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	a.handleInbound(ctx, d)
}

func (a *terminalActor) safeSendRecord(runCtx context.Context, reqDone <-chan struct{}, reqErr func() error, record string) sendResult {
	// Avoid consuming a sequence number or transmitting over UDP if the caller
	// already timed out or canceled while queued in sendCh / autoReplyCh.
	if reqDone != nil {
		select {
		case <-reqDone:
			if reqErr != nil {
				if err := reqErr(); err != nil {
					return sendResult{err: err}
				}
			}
			return sendResult{err: context.Canceled}
		default:
		}
	}
	var res sendResult
	func() {
		defer func() {
			if r := recover(); r != nil {
				a.logger.ErrorContext(runCtx, "panic recovered sending record", "panic", r, "stack", string(debug.Stack()))
				res = sendResult{err: fmt.Errorf("internal panic sending record: %v", r)}
			}
		}()
		res = a.sendRecordWithRetry(runCtx, reqDone, reqErr, record)
	}()
	return res
}

func (a *terminalActor) handleInbound(ctx context.Context, d inboundDatagram) {
	a.packetsIn.Add(1)
	a.mu.Lock()
	a.lastSeen = time.Now().UTC()
	if d.from.Port() != 0 {
		a.peerPort = d.from.Port()
	}
	a.mu.Unlock()

	switch d.pkt.Type {
	case BlockConfigRequest:
		a.sendConfigData(ctx, d.from)
	case BlockDataEight:
		a.handleDataEight(ctx, d.from, d.pkt)
	case BlockDataAck:
		a.logger.DebugContext(ctx, "ignoring unsolicited DataAck", "seq", d.pkt.Seq, "status", d.pkt.AckStatus)
	case BlockLivePulse, BlockConfigData, BlockReset, BlockDataEightAck,
		BlockDataEleven, BlockDataTwelve, BlockEncConfigRequest, BlockEncDataEight, BlockEncDataAck:
		a.logger.DebugContext(ctx, "unhandled inbound block type", "type", d.pkt.Type, "seq", d.pkt.Seq)
	default:
		a.logger.DebugContext(ctx, "unknown inbound block type", "type", d.pkt.Type, "seq", d.pkt.Seq)
	}
}

func (a *terminalActor) sendReply(ctx context.Context, dst netip.AddrPort, pkt Packet, label string) bool {
	raw, err := EncodeTo(a.txBuf[:], pkt)
	if err != nil {
		a.logger.ErrorContext(ctx, "encode "+label+" failed", "err", err)
		return false
	}
	if err := a.sendUDP(dst, raw); err != nil {
		a.logger.ErrorContext(ctx, "send "+label+" failed", "err", err)
		return false
	}
	a.packetsOut.Add(1)
	a.mu.Lock()
	a.configured = true
	a.mu.Unlock()
	return true
}

func clampUint16(v int) uint16 {
	if v <= 0 {
		return 0
	}
	if v > math.MaxUint16 {
		return math.MaxUint16
	}
	return uint16(v)
}

func clampUint32(v int) uint32 {
	if v <= 0 {
		return 0
	}
	if uint64(v) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(v)
}

func (a *terminalActor) sendConfigData(ctx context.Context, dst netip.AddrPort) {
	// A ConfigRequest marks a fresh terminal boot/session; reset both sequence
	// counters so the controller's first post-reboot DataEight (Seq=1) is never
	// dropped as a duplicate and the next outbound DataEleven starts cleanly at Seq=1.
	a.configRequests.Add(1)
	a.consecutiveTimeouts.Store(0)
	a.mu.Lock()
	a.lastRecvSeq = 0
	a.lastSentSeq = 0
	a.mu.Unlock()

	// When FlagSubtermSupport is set, the master controller firmware multiplexes
	// RS-485 sub-terminals internally, so ConfigData carries only the master
	// controller's own DID (DID..DID) while DeviceRangeStart..DeviceRangeEnd
	// governs TermProto address routing on the server side.
	cfgRangeStart := clampUint32(a.cfg.DeviceRangeStart)
	cfgRangeEnd := clampUint32(a.cfg.DeviceRangeEnd)
	if a.cfg.Flags&config.FlagSubtermSupport != 0 {
		cfgRangeStart = clampUint32(a.cfg.DID)
		cfgRangeEnd = clampUint32(a.cfg.DID)
	}

	pkt := Packet{
		Seq:  0,
		Type: BlockConfigData,
		Config: &ConfigData{
			ServerIP:         a.serverIP,
			GroupID:          clampUint32(a.cfg.GID),
			DeviceRangeStart: cfgRangeStart,
			DeviceRangeEnd:   cfgRangeEnd,
			BPS:              EncodeConfigBPS(clampUint32(a.cfg.BPS)),
			Mode:             EncodeConfigMode(clampUint32(a.cfg.Mode)),
			InterfaceType:    clampUint32(a.cfg.Type),
			Flags:            clampUint32(a.cfg.Flags),
			PollTimeout:      a.pollTO,
		},
	}
	if a.sendReply(ctx, dst, pkt, "ConfigData") {
		a.logger.InfoContext(ctx, "sent ConfigData", "dst", dst.String())
	}
}

func (a *terminalActor) handleDataEight(ctx context.Context, dst netip.AddrPort, pkt Packet) {
	if !pkt.HasPayload {
		a.sendReply(ctx, dst, Packet{Seq: pkt.Seq, Type: BlockLivePulse}, "LivePulse")
		return
	}

	a.mu.RLock()
	dup := pkt.Seq != 0 && pkt.Seq == a.lastRecvSeq
	a.mu.RUnlock()

	if !dup && !a.processNewDataEight(ctx, pkt) {
		// BookingSink failed; withhold DataEightAck so the terminal retries.
		return
	}
	a.sendReply(ctx, dst, Packet{Seq: pkt.Seq, Type: BlockDataEightAck}, "DataEightAck")
}

// processNewDataEight handles a non-duplicate DataEight payload (capturing SV
// program family, answering U8 clock requests internally, or persisting bookings
// via onBook). Returns false only when onBook fails and DataEightAck must be withheld.
func (a *terminalActor) processNewDataEight(ctx context.Context, pkt Packet) bool {
	gid, did, ok := pkt.GroupAndDeviceID()
	if !ok {
		gid, did = a.cfg.GID, a.cfg.DID
	}
	rec := pkt.PayloadString(a.cfg.Encoding)

	// Capture firmware program family from "<addr>0SV1YYMMDDHHMM<prog>..." status replies.
	if len(rec) >= svProgramOffset+svProgramMinLen && rec[recordTypeIdx:recordTypeIdx+len(svPrefix)] == svPrefix {
		a.mu.Lock()
		a.observedProgram = strings.TrimSpace(rec[svProgramOffset:])
		a.mu.Unlock()
	}

	// Handle terminal U8 time-sync request internally: acknowledge DataEight
	// immediately and enqueue "<addr> U1YYMMDDHHMMSS" without forwarding U8 as a booking.
	if len(rec) >= timeRequestMinLen && strings.TrimSpace(rec[recordTypeIdx:]) == TimeRequestSuffix {
		reqAddr := a.cfg.TerminalAddress()
		if ok {
			reqAddr = rec[:AddrLen]
		}
		reply := reqAddr + DateTimeWritePrefix + time.Now().In(a.loc).Format(DateTimeWriteLayout)
		select {
		case a.autoReplyCh <- reply:
		default:
			a.logger.WarnContext(ctx, "autoReplyCh full; dropping U8 time response", "addr", reqAddr)
		}
		a.mu.Lock()
		a.lastRecvSeq = pkt.Seq
		a.mu.Unlock()
		return true
	}

	ev := BookingEvent{
		ReceivedAt: time.Now().UTC(),
		TerminalIP: a.cfg.IP,
		TerminalID: a.cfg.TerminalID(),
		GID:        gid,
		DID:        did,
		Seq:        pkt.Seq,
		Record:     rec,
	}
	if a.onBook != nil {
		if err := a.onBook(ctx, ev); err != nil {
			a.logger.ErrorContext(ctx, "booking sink failed; withholding DataEightAck for terminal retry", "seq", pkt.Seq, "err", err)
			return false
		}
	}
	a.bookings.Add(1)
	a.mu.Lock()
	a.lastRecvSeq = pkt.Seq
	a.mu.Unlock()
	return true
}

func (a *terminalActor) sendRecordWithRetry(runCtx context.Context, reqDone <-chan struct{}, reqErr func() error, record string) sendResult {
	if a.readOnly.Load() {
		prefix := record
		for i, count := 0, 0; i < len(record); {
			if count == readOnlyPrefixLen {
				prefix = record[:i]
				break
			}
			_, sz := utf8.DecodeRuneInString(record[i:])
			i += sz
			count++
		}
		a.logger.WarnContext(runCtx, "read-only mode: suppressed outbound terminal record", "prefix", prefix, "len", len(record))
		return sendResult{ackStatus: AckStatusOK, dialogAnswer: "DRY_RUN"}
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
		DeviceID:    clampUint16(a.cfg.DID),
		HasPayload:  true,
		RawPayload:  payload,
	}
	raw, err := EncodeTo(a.cmdBuf[:], pkt)
	if err != nil {
		return sendResult{err: err}
	}

	timer := time.NewTimer(a.ackTimeout)
	defer timer.Stop()

	var lastAckRes sendResult
	var sawNACK bool
	for attempt := 0; attempt <= a.maxRetries; attempt++ {
		if attempt > 0 {
			a.retransmits.Add(1)
			timer.Reset(a.ackTimeout)
		}
		// Refresh peer address on every attempt in case the controller rebooted
		// or changed ephemeral source port while waiting for DataAck.
		dst := a.peerAddr()
		sentAt := time.Now()
		if err := a.sendUDP(dst, raw); err != nil {
			return sendResult{err: fmt.Errorf("udp send to %s: %w", dst, err)}
		}
		a.packetsOut.Add(1)

		ackRes, gotAck, err := a.waitForDataAck(runCtx, reqDone, reqErr, timer, seq)
		if err != nil {
			return sendResult{err: err}
		}
		if gotAck {
			a.consecutiveTimeouts.Store(0)
			a.lastAckRTTMs.Store(time.Since(sentAt).Milliseconds())
			if ackRes.ackStatus == AckStatusNACK {
				a.nacks.Add(1)
				lastAckRes = ackRes
				sawNACK = true
				a.logger.WarnContext(runCtx, "DataEleven NACK (0x0004), retrying", "seq", seq, "attempt", attempt+1)
				continue
			}
			return ackRes
		}
		a.logger.WarnContext(runCtx, "DataEleven ACK timeout, retrying", "seq", seq, "attempt", attempt+1)
	}
	if sawNACK {
		return lastAckRes
	}
	a.consecutiveTimeouts.Add(1)
	return sendResult{err: fmt.Errorf("terminal %s (%s) timed out waiting for DataAck seq=%d", a.cfg.Name, a.cfg.IP, seq)}
}

func (a *terminalActor) waitForDataAck(runCtx context.Context, reqDone <-chan struct{}, reqErr func() error, timer *time.Timer, expectedSeq uint16) (sendResult, bool, error) {
	for {
		select {
		case <-runCtx.Done():
			return sendResult{}, false, runCtx.Err()
		case <-reqDone:
			if reqErr != nil {
				return sendResult{}, false, reqErr()
			}
			return sendResult{}, false, context.Canceled
		case <-timer.C:
			return sendResult{}, false, nil
		case d := <-a.inCh:
			if d.pkt.Type == BlockDataAck && d.pkt.Seq == expectedSeq {
				a.packetsIn.Add(1)
				a.mu.Lock()
				a.lastSeen = time.Now().UTC()
				if d.from.Port() != 0 {
					a.peerPort = d.from.Port()
				}
				a.mu.Unlock()
				ans := charset.Decode(d.pkt.DialogAnswer, a.cfg.Encoding)
				a.putRXBuf(d.rxPool)
				return sendResult{
					ackStatus:    d.pkt.AckStatus,
					dialogAnswer: ans,
				}, true, nil
			}
			a.safeHandleInbound(runCtx, d)
		}
	}
}

func (a *terminalActor) safeSendReset(ctx context.Context) error {
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				a.logger.ErrorContext(ctx, "panic recovered sending BlockReset", "panic", r, "stack", string(debug.Stack()))
				err = fmt.Errorf("internal panic sending BlockReset: %v", r)
			}
		}()
		err = a.sendResetOnActor(ctx)
	}()
	return err
}

func (a *terminalActor) sendResetOnActor(ctx context.Context) error {
	if a.readOnly.Load() {
		a.logger.WarnContext(ctx, "read-only mode: suppressed outbound BlockReset")
		return nil
	}
	raw, err := EncodeTo(a.txBuf[:], Packet{Seq: 0, Type: BlockReset})
	if err != nil {
		return fmt.Errorf("encode BlockReset: %w", err)
	}
	dst := a.peerAddr()
	if err := a.sendUDP(dst, raw); err != nil {
		return fmt.Errorf("send BlockReset to %s: %w", dst, err)
	}
	a.packetsOut.Add(1)
	a.mu.Lock()
	a.configured = false
	a.lastRecvSeq = 0
	a.lastSentSeq = 0
	a.mu.Unlock()
	a.logger.InfoContext(ctx, "sent BlockReset", "dst", dst.String())
	return nil
}

// SendReset queues a 4-byte BlockReset (0x0003, Seq=0) through the actor
// goroutine so it never races with an in-flight DataEleven retry loop,
// resetting both sequence counters and triggering a ConfigRequest re-handshake.
func (a *terminalActor) SendReset(ctx context.Context) error {
	respCh := make(chan error, 1)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-a.doneCh:
		return ErrEngineStopped
	case a.resetCh <- respCh:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-a.doneCh:
		return ErrEngineStopped
	case err := <-respCh:
		return err
	}
}

// SendRecord synchronously delivers a TermProto record to this terminal.
func (a *terminalActor) SendRecord(ctx context.Context, record string) (uint16, string, error) {
	req := sendRequest{
		done:   ctx.Done(),
		errFn:  ctx.Err,
		record: record,
		respCh: make(chan sendResult, 1),
	}
	select {
	case <-ctx.Done():
		return 0, "", ctx.Err()
	case <-a.doneCh:
		return 0, "", ErrEngineStopped
	case a.sendCh <- req:
	}
	select {
	case <-ctx.Done():
		return 0, "", ctx.Err()
	case <-a.doneCh:
		return 0, "", ErrEngineStopped
	case res := <-req.respCh:
		return res.ackStatus, res.dialogAnswer, res.err
	}
}

var (
	// ErrUnknownTerminal is returned when a record targets an unconfigured terminal.
	ErrUnknownTerminal = errors.New("termproto: unknown terminal")
	// ErrEngineStarted is returned when Engine.Start is called more than once.
	ErrEngineStarted = errors.New("termproto: engine already started")
	// ErrEngineStopped is returned when operations target a stopped engine or actor.
	ErrEngineStopped = errors.New("termproto: engine stopped")
	// ErrEngineNotStarted is returned when UDP transmission is attempted before Engine.Start.
	ErrEngineNotStarted = errors.New("termproto: UDP socket not started")
)
