package TermProto

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
)

func TestConfigDataWireBaudTable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		baud     uint32
		wantCode uint32
		roundBPS uint32
	}{
		{baud: 38400, wantCode: 0, roundBPS: 38400},
		{baud: 19200, wantCode: 1, roundBPS: 19200},
		{baud: 9600, wantCode: 2, roundBPS: 9600},
		{baud: 4800, wantCode: 3, roundBPS: 4800},
		{baud: 2400, wantCode: 4, roundBPS: 2400},
		{baud: 1200, wantCode: 5, roundBPS: 1200},
		{baud: 600, wantCode: 6, roundBPS: 600},
		{baud: 300, wantCode: 7, roundBPS: 300},
		// Already-encoded wire enum codes (0..7) must pass through untouched.
		{baud: 0, wantCode: 0, roundBPS: 38400},
		{baud: 2, wantCode: 2, roundBPS: 9600},
		{baud: 7, wantCode: 7, roundBPS: 300},
		// Rates above 38400 saturate to wire code 0.
		{baud: 115200, wantCode: 0, roundBPS: 38400},
	}

	for _, tc := range cases {
		if got := EncodeConfigBPS(tc.baud); got != tc.wantCode {
			t.Errorf("EncodeConfigBPS(%d) = %d, want %d", tc.baud, got, tc.wantCode)
		}
		if got := DecodeConfigBPS(tc.wantCode); got != tc.roundBPS {
			t.Errorf("DecodeConfigBPS(%d) = %d, want %d", tc.wantCode, got, tc.roundBPS)
		}
	}
	if got := DecodeConfigBPS(9600); got != 9600 {
		t.Errorf("DecodeConfigBPS(9600) = %d, want passthrough 9600", got)
	}
}

func TestConfigDataWireModeNormalization(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   uint32
		want uint32
	}{
		{name: "zero defaults to 7E1 with base bits", in: 0, want: config.Mode7E1},
		{name: "legacy 7E1 (120) upgrades to 123 (0x7B)", in: 120, want: 123},
		{name: "explicit 7E1 (123) preserved", in: 123, want: 123},
		{name: "legacy 8N1 (76) upgrades to 79", in: config.ModeDataBits8 | config.ModeParityNone | config.ModeStopBits1, want: 79},
		{name: "7O2 with base bits preserved", in: config.ModeBase | config.ModeDataBits7 | config.ModeParityOdd | config.ModeStopBits2, want: 219},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := EncodeConfigMode(tc.in); got != tc.want {
				t.Fatalf("EncodeConfigMode(%d) = %d (0x%02x), want %d (0x%02x)", tc.in, got, got, tc.want, tc.want)
			}
		})
	}
}

// TestConfigDataLiveCaptureGoldenFrame verifies that sending a 6-byte
// ConfigRequest (000000010309) to TermProto.Engine produces the exact 56-byte
// ConfigData payload observed on live controller reconnects (including wire
// baud code 2 for 9600 bps and wire mode 0x7B = 123 for 7E1).
func TestConfigDataLiveCaptureGoldenFrame(t *testing.T) {
	t.Parallel()
	wantHex := "00000002c000020a000000010000000000000000000000020000007b00000001000000100000038400000000000000000000000000000000"
	wantWire, err := hex.DecodeString(wantHex)
	if err != nil {
		t.Fatalf("decode wantHex: %v", err)
	}

	cfg := config.Config{
		ClientName: "TEST",
		StreamName: "STREAM01",
		HostIP:     "192.0.2.10",
		UDPListen:  "127.0.0.1:0",
		DataDir:    t.TempDir(),
		StagingDir: t.TempDir(),
		Timings: config.TimingConfig{
			AckTimeout:        config.Duration(500 * time.Millisecond),
			MaxRetries:        2,
			AliveTimeout:      config.Duration(30 * time.Second),
			ConfigPollTimeout: 900,
		},
		AppPush: config.AppPushConfig{
			ReconnectDelay:  config.Duration(time.Second),
			ResponseTimeout: config.Duration(time.Second),
		},
		Terminals: []config.TerminalConfig{
			{
				Name:             "AC-0100",
				IP:               "127.0.0.1",
				Port:             0,
				GID:              1,
				DID:              0,
				DeviceRangeStart: 0,
				DeviceRangeEnd:   0,
				BPS:              9600,
				Mode:             120, // legacy 120 must normalize to 123 (0x7B) on wire
				Type:             config.TypeRS485FourWire,
				Flags:            config.FlagSubtermSupport,
				Encoding:         charset.ISO88591,
			},
		},
	}

	eng, err := NewEngine(cfg, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Stop(context.Background()) }()

	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer pc.Close()

	cfgReq, _ := hex.DecodeString("000000010309")
	if _, err := pc.WriteTo(cfgReq, eng.LocalAddr()); err != nil {
		t.Fatalf("WriteTo ConfigRequest: %v", err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, MaxPacketLen)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ReadFrom ConfigData: %v", err)
	}
	if !bytes.Equal(buf[:n], wantWire) {
		t.Fatalf("ConfigData wire mismatch:\n got: %x\nwant: %x", buf[:n], wantWire)
	}
}

// TestDataElevenNACKRetryAndRecovery verifies two live hardware behaviors:
//  1. A persistent DataAck 0x0004 (NACK) is retried maxRetries times on the same
//     sequence number and returns AckStatusNACK without aborting subsequent
//     SendBatches records (such as trailing ">9" commits).
//  2. A transient 0x0004 NACK followed by 0x0003 ACK succeeds on retry.
func TestDataElevenNACKRetryAndRecovery(t *testing.T) {
	t.Parallel()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer pc.Close()
	peerPort := pc.LocalAddr().(*net.UDPAddr).Port

	cfg := config.Config{
		ClientName: "TEST",
		StreamName: "STREAM01",
		HostIP:     "127.0.0.1",
		UDPListen:  "127.0.0.1:0",
		DataDir:    t.TempDir(),
		StagingDir: t.TempDir(),
		Timings: config.TimingConfig{
			AckTimeout:        config.Duration(500 * time.Millisecond),
			MaxRetries:        3,
			AliveTimeout:      config.Duration(30 * time.Second),
			ConfigPollTimeout: 500,
		},
		AppPush: config.AppPushConfig{
			ReconnectDelay:  config.Duration(time.Second),
			ResponseTimeout: config.Duration(time.Second),
		},
		Terminals: []config.TerminalConfig{
			{
				Name:             "AC-0000",
				IP:               "127.0.0.1",
				Port:             peerPort,
				GID:              0,
				DID:              0,
				DeviceRangeStart: 0,
				DeviceRangeEnd:   0,
				BPS:              9600,
				Mode:             config.Mode7E1,
				Encoding:         charset.ISO88591,
			},
		},
	}

	eng, err := NewEngine(cfg, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Stop(context.Background()) }()

	var (
		mu       sync.Mutex
		attempts = map[string]int{}
		seqs     = map[string][]uint16{}
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, MaxPacketLen)
		for {
			_ = pc.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, from, rerr := pc.ReadFrom(buf)
			if rerr != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			pkt, derr := Decode(buf[:n])
			if derr != nil || pkt.Type != BlockDataEleven {
				continue
			}
			rec := pkt.PayloadString(charset.ISO88591)
			mu.Lock()
			attempts[rec]++
			cnt := attempts[rec]
			seqs[rec] = append(seqs[rec], pkt.Seq)
			mu.Unlock()

			status := AckStatusOK
			if strings.Contains(rec, "ALWAYS_NACK") {
				status = AckStatusNACK
			} else if strings.Contains(rec, "TRANSIENT_NACK") && cnt == 1 {
				status = AckStatusNACK
			}
			ackWire, _ := Encode(Packet{Seq: pkt.Seq, Type: BlockDataAck, AckStatus: status})
			_, _ = pc.WriteTo(ackWire, from)
		}
	}()

	// Case 1: Transient NACK recovers on retry 2.
	st, _, err := eng.SendRecord(ctx, "@@", "@@ TRANSIENT_NACK")
	if err != nil || st != AckStatusOK {
		t.Fatalf("transient NACK recovery: st=0x%04x err=%v", st, err)
	}

	// Case 2: Persistent NACK retries 1+3=4 times in SendBatches and still delivers trailing "@@ >9".
	batchErr := eng.SendBatches(ctx, map[string][]string{
		"@@": {"@@ ALWAYS_NACK", "@@ >9"},
	})
	if batchErr == nil || !strings.Contains(batchErr.Error(), "0x0004") {
		t.Fatalf("expected 0x0004 error from SendBatches, got %v", batchErr)
	}

	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if attempts["@@ TRANSIENT_NACK"] != 2 {
		t.Fatalf("expected 2 attempts for transient NACK, got %d", attempts["@@ TRANSIENT_NACK"])
	}
	if attempts["@@ ALWAYS_NACK"] != 4 {
		t.Fatalf("expected 4 attempts (1 + 3 retries) for persistent NACK, got %d", attempts["@@ ALWAYS_NACK"])
	}
	// All retries of the same DataEleven record must reuse the identical sequence number.
	for i := 1; i < len(seqs["@@ ALWAYS_NACK"]); i++ {
		if seqs["@@ ALWAYS_NACK"][i] != seqs["@@ ALWAYS_NACK"][0] {
			t.Fatalf("retry changed seq number: %v", seqs["@@ ALWAYS_NACK"])
		}
	}
	if attempts["@@ >9"] != 1 {
		t.Fatalf("expected trailing '@@ >9' commit to be sent once after NACK, got %d", attempts["@@ >9"])
	}
}

// TestSyncDSTLegacyVsExtendedWireSequence verifies that SyncDST sends the
// 4-step sequence (T8 -> >8E01 -> 14-char >3E01 -> >9) to [660] legacy
// controllers and the 3-step sequence (T8 -> 23-char >3E01 -> >9) to [666]
// extended controllers.
func TestSyncDSTLegacyVsExtendedWireSequence(t *testing.T) {
	t.Parallel()
	pc1, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket pc1: %v", err)
	}
	defer pc1.Close()
	pc2, err := net.ListenPacket("udp4", "127.0.0.2:0")
	if err != nil {
		t.Fatalf("ListenPacket pc2: %v", err)
	}
	defer pc2.Close()

	cfg := config.Config{
		ClientName: "TEST",
		StreamName: "STREAM01",
		HostIP:     "127.0.0.1",
		Timezone:   "Europe/Berlin",
		UDPListen:  "127.0.0.1:0",
		DataDir:    t.TempDir(),
		StagingDir: t.TempDir(),
		Timings: config.TimingConfig{
			AckTimeout:        config.Duration(500 * time.Millisecond),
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
				Name:             "Legacy-660",
				IP:               "127.0.0.1",
				Port:             pc1.LocalAddr().(*net.UDPAddr).Port,
				GID:              0,
				DID:              0,
				DeviceRangeStart: 0,
				DeviceRangeEnd:   0,
				ProgramNumber:    "660-00-X-001",
				BPS:              9600,
				Mode:             config.Mode7E1,
				Encoding:         charset.ISO88591,
			},
			{
				Name:             "Extended-666",
				IP:               "127.0.0.2",
				Port:             pc2.LocalAddr().(*net.UDPAddr).Port,
				GID:              1,
				DID:              0,
				DeviceRangeStart: 0,
				DeviceRangeEnd:   0,
				ProgramNumber:    "666-00-X-001",
				BPS:              9600,
				Mode:             config.Mode7E1,
				Encoding:         charset.ISO88591,
			},
		},
	}

	eng, err := NewEngine(cfg, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Stop(context.Background()) }()

	var (
		mu        sync.Mutex
		gotLeg    []string
		gotExt    []string
		responder = func(pc net.PacketConn, dst *[]string) {
			buf := make([]byte, MaxPacketLen)
			for {
				_ = pc.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
				n, from, rerr := pc.ReadFrom(buf)
				if rerr != nil {
					if ctx.Err() != nil {
						return
					}
					continue
				}
				pkt, derr := Decode(buf[:n])
				if derr != nil || pkt.Type != BlockDataEleven {
					continue
				}
				rec := pkt.PayloadString(charset.ISO88591)
				mu.Lock()
				*dst = append(*dst, rec)
				mu.Unlock()
				ackWire, _ := Encode(Packet{Seq: pkt.Seq, Type: BlockDataAck, AckStatus: AckStatusOK})
				_, _ = pc.WriteTo(ackWire, from)
			}
		}
	)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); responder(pc1, &gotLeg) }()
	go func() { defer wg.Done(); responder(pc2, &gotExt) }()

	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	if err := eng.SyncDST(ctx, now); err != nil {
		t.Fatalf("SyncDST: %v", err)
	}
	cancel()
	wg.Wait()

	if len(gotLeg) != 4 || gotLeg[0] != "@@ T8" || gotLeg[1] != "@@ >8E01" || gotLeg[2] != "@@ >3E01032800" || gotLeg[3] != "@@ >9" {
		t.Fatalf("unexpected legacy [660] DST sequence: %#v", gotLeg)
	}
	if len(gotExt) != 3 || gotExt[0] != "A@ T8" || gotExt[1] != "A@ >3E010328000200+0100" || gotExt[2] != "A@ >9" {
		t.Fatalf("unexpected extended [666] DST sequence: %#v", gotExt)
	}
}

// TestDifferentialEdgeCaseConformity locks in every wire-level boundary and
// safety invariant surfaced during differential fuzzing against reference
// TermProto implementations.
func TestDifferentialEdgeCaseConformity(t *testing.T) {
	t.Parallel()

	// 1. ConfigRequest: 4 bytes (no version) and 6+ bytes are valid; a truncated
	// 5-byte frame (half a uint16 version field) MUST be rejected with ErrInvalidLength.
	if pkt, err := Decode([]byte{0x00, 0x00, 0x00, 0x01}); err != nil || pkt.ConfigVersion != 0 {
		t.Fatalf("4-byte ConfigRequest = (%+v, %v), want version=0 nil err", pkt, err)
	}
	if _, err := Decode([]byte{0x00, 0x00, 0x00, 0x01, 0x30}); !errors.Is(err, ErrInvalidLength) {
		t.Fatalf("5-byte truncated ConfigRequest err = %v, want ErrInvalidLength", err)
	}
	if pkt, err := Decode([]byte{0x00, 0x00, 0x00, 0x01, 0x00, 0x02}); err != nil || pkt.ConfigVersion != 2 {
		t.Fatalf("6-byte ConfigRequest = (%+v, %v), want version=2 nil err", pkt, err)
	}

	// 2. Exhaustive unsigned 16-bit sequence wrap across all 65,536 states.
	for s := range 65536 {
		got := NextSeq(uint16(s))
		want := uint16(s + 1)
		if s == 65535 {
			want = 1
		}
		if got != want {
			t.Fatalf("NextSeq(%d) = %d, want %d", s, got, want)
		}
	}

	// 3. DataEleven exact 501-byte NUL-safe payload limit (10B hdr + 501B + 1B NUL = 512B).
	maxPay := bytes.Repeat([]byte("A"), MaxPacketLen-DataElevenHdr-1)
	if wire, err := Encode(Packet{Seq: 1, Type: BlockDataEleven, DeviceID: 1, HasPayload: true, RawPayload: maxPay}); err != nil || len(wire) != MaxPacketLen {
		t.Fatalf("501-byte DataEleven = (len=%d, err=%v), want len=%d nil err", len(wire), err, MaxPacketLen)
	}
	overPay := bytes.Repeat([]byte("A"), MaxPacketLen-DataElevenHdr)
	if _, err := Encode(Packet{Seq: 1, Type: BlockDataEleven, DeviceID: 1, HasPayload: true, RawPayload: overPay}); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("502-byte DataEleven err = %v, want ErrPayloadTooLarge", err)
	}

	// 4. DataTwelve encodes cleanly as 6B header + payload + single NUL (without
	// stale extra trailing NUL padding) and round-trips cleanly through Decode.
	d12Wire, err := Encode(Packet{Seq: 9, Type: BlockDataTwelve, DeviceID: 3, HasPayload: true, RawPayload: []byte("@@ T8")})
	if err != nil || len(d12Wire) != DataTwelveHdr+len("@@ T8")+1 {
		t.Fatalf("DataTwelve encode = (len=%d, err=%v), want len=%d", len(d12Wire), err, DataTwelveHdr+len("@@ T8")+1)
	}
	if dec, err := Decode(d12Wire); err != nil || dec.DeviceID != 3 || string(dec.RawPayload) != "@@ T8" {
		t.Fatalf("Decode DataTwelve = (%+v, %v), want DeviceID=3 payload=@@ T8", dec, err)
	}

	// 5. DataAck preserves raw high-bit (>= 0x80) and NUL DialogAnswer bytes without UTF-8 corruption.
	ackRaw := []byte{0x00, 0x05, 0x00, 0x13, 0x00, 0x03, 0x80, 0xE4, 0x00}
	if ackPkt, err := Decode(ackRaw); err != nil || !bytes.Equal(ackPkt.DialogAnswer, []byte{0x80, 0xE4, 0x00}) {
		t.Fatalf("DataAck DialogAnswer = (%x, %v), want 80e400", ackPkt.DialogAnswer, err)
	}

	// 6. DataEight strips trailing NULs while preserving non-NUL-terminated payloads intact.
	d8NoNUL := make([]byte, StatusLen+2)
	d8NoNUL[1] = 1
	d8NoNUL[3] = byte(BlockDataEight)
	d8NoNUL[StatusLen] = 'A'
	d8NoNUL[StatusLen+1] = 'B'
	if d8Pkt, err := Decode(d8NoNUL); err != nil || string(d8Pkt.RawPayload) != "AB" {
		t.Fatalf("DataEight without trailing NUL = (%q, %v), want \"AB\"", string(d8Pkt.RawPayload), err)
	}
}
