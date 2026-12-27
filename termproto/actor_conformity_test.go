package TermProto

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
)

func newTestEngineConfig(t *testing.T, termPort int, readOnly bool) config.Config {
	t.Helper()
	cfg := config.Config{
		ClientName: "TEST",
		StreamName: "STREAM01",
		HostIP:     "127.0.0.1",
		Timezone:   "Europe/Berlin",
		UDPListen:  "127.0.0.1:0",
		DataDir:    t.TempDir(),
		StagingDir: t.TempDir(),
		ReadOnly:   readOnly,
		Timings: config.TimingConfig{
			AckTimeout:        config.Duration(250 * time.Millisecond),
			MaxRetries:        1,
			AliveTimeout:      config.Duration(30 * time.Second),
			ConfigPollTimeout: 500,
		},
		AppPush: config.AppPushConfig{
			ReconnectDelay:  config.Duration(time.Second),
			ResponseTimeout: config.Duration(time.Second),
		},
		Terminals: []config.TerminalConfig{
			{
				Name:             "Ctrl-0000",
				IP:               "127.0.0.1",
				Port:             termPort,
				GID:              0,
				DID:              0,
				DeviceRangeStart: 0,
				DeviceRangeEnd:   2,
				BPS:              9600,
				Mode:             config.Mode7E1,
				Type:             1,
				Flags:            16,
				Encoding:         charset.ISO88591,
			},
		},
	}
	return cfg
}

func readPacketWithTimeout(t *testing.T, pc net.PacketConn, timeout time.Duration) (Packet, net.Addr, error) {
	t.Helper()
	buf := make([]byte, MaxPacketLen)
	_ = pc.SetReadDeadline(time.Now().Add(timeout))
	n, from, err := pc.ReadFrom(buf)
	if err != nil {
		return Packet{}, nil, err
	}
	pkt, decErr := Decode(buf[:n])
	return pkt, from, decErr
}

// TestDataEightHeartbeatBookingDedupRebootAndSinkFailure verifies the complete
// inbound DataEight actor state machine:
//   - 68-byte payload-less heartbeat -> 4-byte LivePulse reply,
//   - Booking delivery -> BookingSink invoked once -> DataEightAck sent,
//   - Duplicate Seq -> BookingSink skipped (dedup), DataEightAck still re-sent,
//   - Reboot (ConfigRequest -> ConfigData) resets lastRecvSeq=0 so first post-reboot
//     Seq=1 booking is NOT falsely dropped as a duplicate,
//   - BookingSink error OR panic withholds DataEightAck so terminal retry succeeds.
func TestDataEightHeartbeatBookingDedupRebootAndSinkFailure(t *testing.T) {
	t.Parallel()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer func() { _ = pc.Close() }()

	termAddr, ok := pc.LocalAddr().(*net.UDPAddr)
	if !ok {
		t.Fatalf("unexpected local addr type %T", pc.LocalAddr())
	}

	var (
		sinkMu     sync.Mutex
		received   []BookingEvent
		failNext   atomic.Bool
		panicNext  atomic.Bool
		receivedCh = make(chan BookingEvent, 16)
	)
	sink := func(_ context.Context, ev BookingEvent) error {
		if panicNext.Swap(false) {
			panic("simulated sink panic")
		}
		if failNext.Swap(false) {
			return errors.New("disk full")
		}
		sinkMu.Lock()
		received = append(received, ev)
		sinkMu.Unlock()
		receivedCh <- ev
		return nil
	}

	cfg := newTestEngineConfig(t, termAddr.Port, false)
	eng, err := NewEngine(cfg, sink, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	if err := eng.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = eng.Stop(context.Background()) }()

	engAddr := eng.LocalAddr()
	if engAddr == nil {
		t.Fatal("LocalAddr returned nil")
	}

	sendPkt := func(pkt Packet) {
		t.Helper()
		raw, encErr := Encode(pkt)
		if encErr != nil {
			t.Fatalf("Encode: %v", encErr)
		}
		if _, werr := pc.WriteTo(raw, engAddr); werr != nil {
			t.Fatalf("WriteTo: %v", werr)
		}
	}

	// 1. Heartbeat (68-byte DataEight without payload) -> LivePulse.
	sendPkt(Packet{Seq: 7, Type: BlockDataEight, HasPayload: false})
	reply, _, err := readPacketWithTimeout(t, pc, 2*time.Second)
	if err != nil || reply.Type != BlockLivePulse || reply.Seq != 7 {
		t.Fatalf("heartbeat reply = (%+v, %v), want LivePulse seq=7", reply, err)
	}

	// 2. First booking Seq=1 -> delivered + DataEightAck.
	booking1 := "@A0A02612272100000000000012345"
	sendPkt(Packet{Seq: 1, Type: BlockDataEight, HasPayload: true, RawPayload: []byte(booking1)})
	reply, _, err = readPacketWithTimeout(t, pc, 2*time.Second)
	if err != nil || reply.Type != BlockDataEightAck || reply.Seq != 1 {
		t.Fatalf("booking1 reply = (%+v, %v), want DataEightAck seq=1", reply, err)
	}
	ev1 := <-receivedCh
	if ev1.GID != 0 || ev1.DID != 1 || ev1.Seq != 1 || ev1.Record != booking1 {
		t.Fatalf("unexpected ev1: %+v", ev1)
	}

	// 3. Duplicate Seq=1 -> DataEightAck re-sent, BookingSink NOT re-invoked.
	sendPkt(Packet{Seq: 1, Type: BlockDataEight, HasPayload: true, RawPayload: []byte(booking1)})
	reply, _, err = readPacketWithTimeout(t, pc, 2*time.Second)
	if err != nil || reply.Type != BlockDataEightAck || reply.Seq != 1 {
		t.Fatalf("duplicate reply = (%+v, %v), want DataEightAck seq=1", reply, err)
	}

	// 4. Terminal reboot: ConfigRequest -> ConfigData resets lastRecvSeq=0.
	sendPkt(Packet{Seq: 0, Type: BlockConfigRequest, ConfigVersion: 0x0309})
	reply, _, err = readPacketWithTimeout(t, pc, 2*time.Second)
	if err != nil || reply.Type != BlockConfigData {
		t.Fatalf("reboot ConfigRequest reply = (%+v, %v), want ConfigData", reply, err)
	}

	// First post-reboot booking reuses Seq=1 -> MUST be delivered, NOT dropped as duplicate!
	bookingPostReboot := "@A0A02612272101000000000099999"
	sendPkt(Packet{Seq: 1, Type: BlockDataEight, HasPayload: true, RawPayload: []byte(bookingPostReboot)})
	reply, _, err = readPacketWithTimeout(t, pc, 2*time.Second)
	if err != nil || reply.Type != BlockDataEightAck || reply.Seq != 1 {
		t.Fatalf("post-reboot booking reply = (%+v, %v), want DataEightAck seq=1", reply, err)
	}
	ev2 := <-receivedCh
	if ev2.Record != bookingPostReboot {
		t.Fatalf("post-reboot booking = %q, want %q", ev2.Record, bookingPostReboot)
	}

	// 5. BookingSink error -> DataEightAck withheld; retry with same Seq=2 succeeds.
	failNext.Store(true)
	booking2 := "@@0B12612272102000000000054321"
	sendPkt(Packet{Seq: 2, Type: BlockDataEight, HasPayload: true, RawPayload: []byte(booking2)})
	if _, _, err := readPacketWithTimeout(t, pc, 150*time.Millisecond); err == nil {
		t.Fatal("expected DataEightAck to be withheld on sink error")
	}
	sendPkt(Packet{Seq: 2, Type: BlockDataEight, HasPayload: true, RawPayload: []byte(booking2)})
	reply, _, err = readPacketWithTimeout(t, pc, 2*time.Second)
	if err != nil || reply.Type != BlockDataEightAck || reply.Seq != 2 {
		t.Fatalf("retry after sink error = (%+v, %v), want DataEightAck seq=2", reply, err)
	}
	<-receivedCh

	// 6. BookingSink panic -> recovered, DataEightAck withheld; retry Seq=3 succeeds.
	panicNext.Store(true)
	booking3 := "@B0B12612272103000000000011111"
	sendPkt(Packet{Seq: 3, Type: BlockDataEight, HasPayload: true, RawPayload: []byte(booking3)})
	if _, _, err := readPacketWithTimeout(t, pc, 150*time.Millisecond); err == nil {
		t.Fatal("expected DataEightAck to be withheld on sink panic")
	}
	sendPkt(Packet{Seq: 3, Type: BlockDataEight, HasPayload: true, RawPayload: []byte(booking3)})
	reply, _, err = readPacketWithTimeout(t, pc, 2*time.Second)
	if err != nil || reply.Type != BlockDataEightAck || reply.Seq != 3 {
		t.Fatalf("retry after sink panic = (%+v, %v), want DataEightAck seq=3", reply, err)
	}
	<-receivedCh

	sinkMu.Lock()
	total := len(received)
	sinkMu.Unlock()
	if total != 4 {
		t.Fatalf("expected exactly 4 unique bookings delivered, got %d", total)
	}
}

// TestDataEightU8AutoReplyAndSVProgramDetection verifies that:
//   - A sub-terminal "@B0U8" clock request is ACKed, NOT forwarded to BookingSink,
//     and automatically triggers an outbound DataEleven "@B U1YYMMDDHHMMSS".
//   - An inbound "@@0SV1..." status record captures ObservedProgram and dynamically
//     updates IsDSTExtended("@@") for [660] legacy controllers.
func TestDataEightU8AutoReplyAndSVProgramDetection(t *testing.T) {
	t.Parallel()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer func() { _ = pc.Close() }()

	termAddr, ok := pc.LocalAddr().(*net.UDPAddr)
	if !ok {
		t.Fatalf("unexpected local addr type %T", pc.LocalAddr())
	}

	var sinkRecords []string
	var sinkMu sync.Mutex
	sink := func(_ context.Context, ev BookingEvent) error {
		sinkMu.Lock()
		sinkRecords = append(sinkRecords, ev.Record)
		sinkMu.Unlock()
		return nil
	}

	cfg := newTestEngineConfig(t, termAddr.Port, false)
	eng, err := NewEngine(cfg, sink, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	if err := eng.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = eng.Stop(context.Background()) }()

	engAddr := eng.LocalAddr()
	if engAddr == nil {
		t.Fatal("LocalAddr returned nil")
	}

	// Send sub-terminal "@B0U8" clock request.
	rawU8, err := Encode(Packet{Seq: 10, Type: BlockDataEight, HasPayload: true, RawPayload: []byte("@B0U8")})
	if err != nil {
		t.Fatalf("Encode U8: %v", err)
	}
	if _, err := pc.WriteTo(rawU8, engAddr); err != nil {
		t.Fatalf("WriteTo U8: %v", err)
	}

	// Expect DataEightAck(seq=10) AND automatic DataEleven("@B U1YYMMDDHHMMSS").
	var sawEightAck, sawU1 bool
	for range 4 {
		pkt, from, rerr := readPacketWithTimeout(t, pc, 2*time.Second)
		if rerr != nil {
			break
		}
		if pkt.Type == BlockDataEightAck && pkt.Seq == 10 {
			sawEightAck = true
		}
		if pkt.Type == BlockDataEleven {
			rec := pkt.PayloadString(charset.ISO88591)
			if strings.HasPrefix(rec, "@B U1") && len(rec) == len("@B U1")+len(DateTimeWriteLayout) {
				sawU1 = true
				ackRaw, _ := Encode(Packet{Seq: pkt.Seq, Type: BlockDataAck, AckStatus: AckStatusOK})
				_, _ = pc.WriteTo(ackRaw, from)
			}
		}
		if sawEightAck && sawU1 {
			break
		}
	}
	if !sawEightAck || !sawU1 {
		t.Fatalf("U8 auto-reply incomplete: sawEightAck=%v sawU1=%v", sawEightAck, sawU1)
	}

	sinkMu.Lock()
	for _, r := range sinkRecords {
		if strings.Contains(r, "U8") {
			t.Fatalf("U8 request must not be forwarded to BookingSink, got %q", r)
		}
	}
	sinkMu.Unlock()

	// Send SV firmware status reply identifying a [660] legacy controller.
	svRec := "@@0SV12612272100660-00-X-001"
	rawSV, err := Encode(Packet{Seq: 11, Type: BlockDataEight, HasPayload: true, RawPayload: []byte(svRec)})
	if err != nil {
		t.Fatalf("Encode SV: %v", err)
	}
	if _, err := pc.WriteTo(rawSV, engAddr); err != nil {
		t.Fatalf("WriteTo SV: %v", err)
	}
	reply, _, err := readPacketWithTimeout(t, pc, 2*time.Second)
	if err != nil || reply.Type != BlockDataEightAck || reply.Seq != 11 {
		t.Fatalf("SV reply = (%+v, %v), want DataEightAck seq=11", reply, err)
	}
	if eng.IsDSTExtended("@@") {
		t.Fatal("expected IsDSTExtended('@@') == false after observing 660-00-X-001 SV reply")
	}
	health := eng.Health()
	if len(health) != 1 || health[0].ObservedProgram != "660-00-X-001" {
		t.Fatalf("unexpected ObservedProgram in Health(): %+v", health)
	}
}

// TestSendRecordCanceledWhileQueuedSkipsWireTransmit verifies that a caller
// whose context cancels while queued in actor.sendCh does not allocate a
// sequence number or transmit a stale DataEleven over UDP.
func TestSendRecordCanceledWhileQueuedSkipsWireTransmit(t *testing.T) {
	t.Parallel()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer func() { _ = pc.Close() }()

	termAddr, ok := pc.LocalAddr().(*net.UDPAddr)
	if !ok {
		t.Fatalf("unexpected local addr type %T", pc.LocalAddr())
	}
	cfg := newTestEngineConfig(t, termAddr.Port, false)
	eng, err := NewEngine(cfg, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	if err := eng.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = eng.Stop(context.Background()) }()

	// Hold the first request in-flight while queuing a second request whose context
	// is canceled before the first request receives its ACK.
	firstDone := make(chan error, 1)
	go func() {
		_, _, serr := eng.SendRecord(t.Context(), "@@", "@@ FIRST")
		firstDone <- serr
	}()

	// Receive the FIRST DataEleven before queuing and canceling the second.
	pkt1, from1, err := readPacketWithTimeout(t, pc, 2*time.Second)
	if err != nil || pkt1.Type != BlockDataEleven || pkt1.PayloadString(charset.ISO88591) != "@@ FIRST" {
		t.Fatalf("first DataEleven = (%+v, %v)", pkt1, err)
	}

	req2Ctx, cancel2 := context.WithCancel(t.Context())
	secondDone := make(chan error, 1)
	go func() {
		_, _, serr := eng.SendRecord(req2Ctx, "@@", "@@ SHOULD_NOT_SEND")
		secondDone <- serr
	}()
	// Give req2 time to enter sendCh, then cancel it while FIRST is still waiting for ACK.
	time.Sleep(30 * time.Millisecond)
	cancel2()
	if err := <-secondDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled queued SendRecord = %v, want context.Canceled", err)
	}

	// ACK FIRST and send THIRD; THIRD must get Seq=2 (no seq wasted, SHOULD_NOT_SEND never transmitted).
	ack1, _ := Encode(Packet{Seq: pkt1.Seq, Type: BlockDataAck, AckStatus: AckStatusOK})
	_, _ = pc.WriteTo(ack1, from1)
	if err := <-firstDone; err != nil {
		t.Fatalf("first SendRecord err: %v", err)
	}

	thirdDone := make(chan error, 1)
	go func() {
		_, _, serr := eng.SendRecord(t.Context(), "@@", "@@ THIRD")
		thirdDone <- serr
	}()
	pkt3, from3, err := readPacketWithTimeout(t, pc, 2*time.Second)
	if err != nil || pkt3.PayloadString(charset.ISO88591) != "@@ THIRD" {
		t.Fatalf("expected @@ THIRD (never @@ SHOULD_NOT_SEND), got (%q, %v)", pkt3.PayloadString(charset.ISO88591), err)
	}
	if pkt3.Seq != NextSeq(pkt1.Seq) {
		t.Fatalf("expected seq=%d (no seq wasted on canceled queued req), got %d", NextSeq(pkt1.Seq), pkt3.Seq)
	}
	ack3, _ := Encode(Packet{Seq: pkt3.Seq, Type: BlockDataAck, AckStatus: AckStatusOK})
	_, _ = pc.WriteTo(ack3, from3)
	if err := <-thirdDone; err != nil {
		t.Fatalf("third SendRecord err: %v", err)
	}
}

// TestEngineHooksLifecycleAndBatchHelpers covers SetRawIOHook, SetConfigAuditHook
// (including panic recovery), Start/Stop lifecycle guards, SendToGIDDID,
// ParseAddress/GroupAndDeviceID, BroadcastCommit, SyncDateTime, and ReadOnly mode.
func TestEngineHooksLifecycleAndBatchHelpers(t *testing.T) {
	t.Parallel()

	// Address & GroupAndDeviceID boundary tests.
	if gid, did, ok := ParseAddress("@@"); !ok || gid != 0 || did != 0 {
		t.Fatalf("ParseAddress('@@') = (%d, %d, %v)", gid, did, ok)
	}
	if gid, did, ok := ParseAddress("\x7f\x7f"); !ok || gid != 63 || did != 63 {
		t.Fatalf("ParseAddress(63,63) = (%d, %d, %v)", gid, did, ok)
	}
	for _, bad := range []string{"", "@", "??", "\x80@"} {
		if _, _, ok := ParseAddress(bad); ok {
			t.Fatalf("ParseAddress(%q) unexpectedly succeeded", bad)
		}
	}
	if _, _, ok := (Packet{RawPayload: []byte("@")}).GroupAndDeviceID(); ok {
		t.Fatal("GroupAndDeviceID on 1-byte payload unexpectedly succeeded")
	}
	if gid, did, ok := (Packet{RawPayload: []byte("A@0A0...")}).GroupAndDeviceID(); !ok || gid != 1 || did != 0 {
		t.Fatalf("GroupAndDeviceID('A@...') = (%d, %d, %v)", gid, did, ok)
	}

	// Read-only engine with panicking hooks + batch helpers + lifecycle guards.
	cfg := newTestEngineConfig(t, 10001, true)
	eng, err := NewEngine(cfg, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	if eng.LocalAddr() != nil {
		t.Fatalf("expected nil LocalAddr before Start, got %v", eng.LocalAddr())
	}
	if eng.DroppedPackets() != 0 {
		t.Fatalf("expected 0 DroppedPackets, got %d", eng.DroppedPackets())
	}

	var rawCalls, auditCalls atomic.Int32
	eng.SetRawIOHook(func(_ string, _ netip.AddrPort, _, _ uint16, _ []byte) {
		rawCalls.Add(1)
		panic("raw hook panic")
	})
	eng.SetConfigAuditHook(func(_, _, _, _, _ string, _ error) {
		auditCalls.Add(1)
		panic("audit hook panic")
	})

	if err := eng.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := eng.Start(t.Context()); !errors.Is(err, ErrEngineStarted) {
		t.Fatalf("second Start = %v, want ErrEngineStarted", err)
	}

	// SendToGIDDID validation + read-only dry-run + audit hook panic recovery.
	if _, _, err := eng.SendToGIDDID(t.Context(), 64, 0, "@@ >9"); !errors.Is(err, ErrInvalidAddress) {
		t.Fatalf("SendToGIDDID(64,0) = %v, want ErrInvalidAddress", err)
	}
	status, dialog, err := eng.SendToGIDDID(t.Context(), 0, 0, "@@ >9")
	if err != nil || status != AckStatusOK || dialog != "DRY_RUN" {
		t.Fatalf("read-only SendToGIDDID = (%d, %q, %v)", status, dialog, err)
	}
	if auditCalls.Load() == 0 {
		t.Fatal("expected ConfigAuditHook to be invoked")
	}

	// BroadcastCommit & SyncDateTime in read-only mode cover all 3 sub-addresses (@@, @A, @B).
	if err := eng.BroadcastCommit(t.Context()); err != nil {
		t.Fatalf("BroadcastCommit: %v", err)
	}
	if err := eng.SyncDateTime(t.Context(), time.Date(2026, 12, 27, 21, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("SyncDateTime: %v", err)
	}

	// Trigger RawIOHook panic recovery by sending a malformed datagram to the engine socket.
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer func() { _ = pc.Close() }()
	_, _ = pc.WriteTo([]byte{0x00, 0x01, 0xFF, 0xFF}, eng.LocalAddr())
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && rawCalls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if rawCalls.Load() == 0 {
		t.Fatal("expected RawIOHook to be invoked on inbound UDP packet")
	}

	// Stop is idempotent and prevents subsequent Start.
	if err := eng.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := eng.Stop(t.Context()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if err := eng.Start(t.Context()); !errors.Is(err, ErrEngineStopped) {
		t.Fatalf("Start after Stop = %v, want ErrEngineStopped", err)
	}
}

// TestDSTEdgeCasesAndHalfHourZones verifies DST calculation for non-European
// timezones including 30-minute DST shifts (Australia/Lord_Howe), UTC sentinels,
// and exact transition-minute boundaries.
func TestDSTEdgeCasesAndHalfHourZones(t *testing.T) {
	t.Parallel()

	// UTC has no DST transitions -> disabled sentinels.
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	if got := FormatDSTRecord("@@", now, time.UTC, true); got != "@@ >3E01----------+0000" {
		t.Fatalf("UTC extended DST = %q", got)
	}
	if got := FormatDSTRecord("@@", now, time.UTC, false); got != "@@ >3E01----00" {
		t.Fatalf("UTC legacy DST = %q", got)
	}

	// Australia/Lord_Howe observes a 30-minute DST offset (+0030 / -0030).
	if lh, err := time.LoadLocation("Australia/Lord_Howe"); err == nil {
		winter := time.Date(2026, 7, 1, 0, 0, 0, 0, lh)
		rec := FormatDSTRecord("A@", winter, lh, true)
		if !strings.HasSuffix(rec, "+0030") {
			t.Fatalf("Lord Howe spring DST = %q, want suffix +0030", rec)
		}
		summer := time.Date(2026, 12, 1, 0, 0, 0, 0, lh)
		rec = FormatDSTRecord("A@", summer, lh, true)
		if !strings.HasSuffix(rec, "-0030") {
			t.Fatalf("Lord Howe autumn DST = %q, want suffix -0030", rec)
		}
	}

	// Exact transition boundary in Europe/Berlin: 2027-03-28 00:59 UTC vs 01:00 UTC.
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("LoadLocation Europe/Berlin: %v", err)
	}
	before := time.Date(2027, 3, 28, 0, 59, 0, 0, time.UTC)
	if got := FormatDSTRecord("A@", before, berlin, true); got != "A@ >3E010328000200+0100" {
		t.Fatalf("T-1m Berlin DST = %q, want spring 0328", got)
	}
	atShift := time.Date(2027, 3, 28, 1, 0, 0, 0, time.UTC)
	if got := FormatDSTRecord("A@", atShift, berlin, true); got != "A@ >3E011031000300-0100" {
		t.Fatalf("T+0m Berlin DST = %q, want autumn 1031", got)
	}
}
