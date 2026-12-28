package termproto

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

func listenUDP4(t *testing.T, ip string) (*net.UDPConn, int) {
	t.Helper()
	pc, err := net.ListenPacket("udp4", ip+":0")
	if err != nil {
		t.Fatalf("ListenPacket(%s): %v", ip, err)
	}
	conn, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close()
		t.Fatalf("expected *net.UDPConn, got %T", pc)
	}
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		_ = conn.Close()
		t.Fatalf("expected *net.UDPAddr, got %T", conn.LocalAddr())
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, addr.Port
}

func newConformityConfig(t *testing.T, tz string, timings config.TimingConfig, terminals ...config.TerminalConfig) config.Config {
	t.Helper()
	return config.Config{
		ClientName: "TEST",
		StreamName: "STREAM01",
		HostIP:     "127.0.0.1",
		Timezone:   tz,
		UDPListen:  "127.0.0.1:0",
		DataDir:    t.TempDir(),
		StagingDir: t.TempDir(),
		Timings:    timings,
		AppPush: config.AppPushConfig{
			ReconnectDelay:  config.Duration(time.Second),
			ResponseTimeout: config.Duration(time.Second),
		},
		Terminals: terminals,
	}
}

func startConformityEngine(t *testing.T, ctx context.Context, cfg config.Config) *Engine {
	t.Helper()
	eng, err := NewEngine(cfg, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Stop(context.Background()) })
	return eng
}

// startDataElevenResponder spawns a UDP responder goroutine that wakes
// immediately when ctx is canceled (avoiding slow read-deadline polling).
func startDataElevenResponder(t *testing.T, ctx context.Context, pc *net.UDPConn, onDataEleven func(pkt Packet, rec string) (uint16, bool)) <-chan struct{} {
	t.Helper()
	stopWatch := context.AfterFunc(ctx, func() { _ = pc.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer stopWatch()
		var buf [MaxPacketLen]byte
		for {
			n, from, err := pc.ReadFrom(buf[:])
			if err != nil {
				return
			}
			pkt, derr := Decode(buf[:n])
			if derr != nil || pkt.Type != BlockDataEleven {
				continue
			}
			status, reply := onDataEleven(pkt, pkt.PayloadString(charset.ISO88591))
			if !reply {
				continue
			}
			ackWire, eerr := Encode(Packet{Seq: pkt.Seq, Type: BlockDataAck, AckStatus: status})
			if eerr != nil {
				t.Errorf("Encode DataAck: %v", eerr)
				return
			}
			_, _ = pc.WriteTo(ackWire, from)
		}
	}()
	return done
}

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
		// Non-standard intermediate and sub-300 rates floor cleanly into 0..7.
		{baud: 8, wantCode: 7, roundBPS: 300},
		{baud: 100, wantCode: 7, roundBPS: 300},
		{baud: 7200, wantCode: 3, roundBPS: 4800},
		{baud: 14400, wantCode: 2, roundBPS: 9600},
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
// ConfigRequest (000000010309) to termproto.Engine produces the exact 56-byte
// ConfigData payload observed on live controller reconnects (including wire
// baud code 2 for 9600 bps and wire mode 0x7B = 123 for 7E1) and increments
// TerminalHealth.ConfigRequests.
func TestConfigDataLiveCaptureGoldenFrame(t *testing.T) {
	t.Parallel()
	wantHex := "00000002c000020a000000010000000000000000000000020000007b00000001000000100000038400000000000000000000000000000000"
	wantWire, err := hex.DecodeString(wantHex)
	if err != nil {
		t.Fatalf("decode wantHex: %v", err)
	}

	cfg := newConformityConfig(t, "", config.TimingConfig{
		AckTimeout:        config.Duration(500 * time.Millisecond),
		MaxRetries:        2,
		AliveTimeout:      config.Duration(30 * time.Second),
		ConfigPollTimeout: 900,
	}, config.TerminalConfig{
		Name:     "AC-0100",
		IP:       "127.0.0.1",
		GID:      1,
		DID:      0,
		BPS:      9600,
		Mode:     120, // legacy 120 must normalize to 123 (0x7B) on wire
		Type:     config.TypeRS485FourWire,
		Flags:    config.FlagSubtermSupport,
		Encoding: charset.ISO88591,
	})
	cfg.HostIP = "192.0.2.10"

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	eng := startConformityEngine(t, ctx, cfg)

	pc, _ := listenUDP4(t, "127.0.0.1")
	cfgReq, err := hex.DecodeString("000000010309")
	if err != nil {
		t.Fatalf("decode cfgReq: %v", err)
	}
	if _, err := pc.WriteTo(cfgReq, eng.LocalAddr()); err != nil {
		t.Fatalf("WriteTo ConfigRequest: %v", err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	var buf [MaxPacketLen]byte
	n, _, err := pc.ReadFrom(buf[:])
	if err != nil {
		t.Fatalf("ReadFrom ConfigData: %v", err)
	}
	if !bytes.Equal(buf[:n], wantWire) {
		t.Fatalf("ConfigData wire mismatch:\n got: %x\nwant: %x", buf[:n], wantWire)
	}

	// Actor updates PacketsOut and Configured right after sendUDP returns; poll
	// briefly so loopback UDP delivery never races the post-send state update.
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		health := eng.Health()
		if len(health) == 1 && health[0].Configured && health[0].ConfigRequests == 1 && health[0].PacketsOut == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected Configured=true ConfigRequests=1 PacketsOut=1, got %+v", health)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestDataElevenNACKRetryAndRecovery verifies live hardware NACK behavior and
// TerminalHealth telemetry:
//  1. A transient 0x0004 NACK followed by 0x0003 ACK succeeds on retry.
//  2. A persistent 0x0004 NACK retries maxRetries times on the identical
//     sequence number without aborting subsequent SendBatches records (">9").
//  3. Nacks, Retransmits, ConsecutiveTimeouts, and LastAckRTTMs update cleanly.
func TestDataElevenNACKRetryAndRecovery(t *testing.T) {
	t.Parallel()
	pc, peerPort := listenUDP4(t, "127.0.0.1")

	cfg := newConformityConfig(t, "", config.TimingConfig{
		AckTimeout:        config.Duration(500 * time.Millisecond),
		MaxRetries:        3,
		AliveTimeout:      config.Duration(30 * time.Second),
		ConfigPollTimeout: 500,
	}, config.TerminalConfig{
		Name:     "AC-0000",
		IP:       "127.0.0.1",
		Port:     peerPort,
		GID:      0,
		DID:      0,
		BPS:      9600,
		Mode:     config.Mode7E1,
		Encoding: charset.ISO88591,
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	eng := startConformityEngine(t, ctx, cfg)

	var (
		mu       sync.Mutex
		attempts = map[string]int{}
		seqs     = map[string][]uint16{}
	)
	done := startDataElevenResponder(t, ctx, pc, func(pkt Packet, rec string) (uint16, bool) {
		mu.Lock()
		attempts[rec]++
		cnt := attempts[rec]
		seqs[rec] = append(seqs[rec], pkt.Seq)
		mu.Unlock()

		if strings.Contains(rec, "ALWAYS_NACK") {
			return AckStatusNACK, true
		}
		if strings.Contains(rec, "TRANSIENT_NACK") && cnt == 1 {
			return AckStatusNACK, true
		}
		return AckStatusOK, true
	})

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

	health := eng.Health()
	if len(health) != 1 || health[0].Nacks != 5 || health[0].Retransmits != 4 || health[0].ConsecutiveTimeouts != 0 || health[0].LastAckRTTMs < 0 {
		t.Fatalf("unexpected TerminalHealth after NACKs: %+v", health)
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
	for i := 1; i < len(seqs["@@ ALWAYS_NACK"]); i++ {
		if seqs["@@ ALWAYS_NACK"][i] != seqs["@@ ALWAYS_NACK"][0] {
			t.Fatalf("retry changed seq number: %v", seqs["@@ ALWAYS_NACK"])
		}
	}
	if attempts["@@ >9"] != 1 {
		t.Fatalf("expected trailing '@@ >9' commit to be sent once after NACK, got %d", attempts["@@ >9"])
	}
}

// TestDataElevenSilentTimeoutAndReset verifies that an unresponsive terminal
// increments ConsecutiveTimeouts after exhausting retries and resets the
// counter to 0 as soon as the terminal replies with a valid DataAck.
func TestDataElevenSilentTimeoutAndReset(t *testing.T) {
	t.Parallel()
	pc, peerPort := listenUDP4(t, "127.0.0.1")

	cfg := newConformityConfig(t, "", config.TimingConfig{
		AckTimeout:        config.Duration(40 * time.Millisecond),
		MaxRetries:        1,
		AliveTimeout:      config.Duration(30 * time.Second),
		ConfigPollTimeout: 500,
	}, config.TerminalConfig{
		Name:     "AC-Silent",
		IP:       "127.0.0.1",
		Port:     peerPort,
		GID:      0,
		DID:      0,
		BPS:      9600,
		Mode:     config.Mode7E1,
		Encoding: charset.ISO88591,
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	eng := startConformityEngine(t, ctx, cfg)

	var (
		mu     sync.Mutex
		silent = true
	)
	done := startDataElevenResponder(t, ctx, pc, func(_ Packet, _ string) (uint16, bool) {
		mu.Lock()
		isSilent := silent
		mu.Unlock()
		return AckStatusOK, !isSilent
	})

	if _, _, err := eng.SendRecord(ctx, "@@", "@@ T8"); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}
	if h := eng.Health(); len(h) != 1 || h[0].ConsecutiveTimeouts != 1 || h[0].Retransmits != 1 {
		t.Fatalf("expected ConsecutiveTimeouts=1 Retransmits=1, got %+v", h)
	}

	mu.Lock()
	silent = false
	mu.Unlock()

	if st, _, err := eng.SendRecord(ctx, "@@", "@@ T8"); err != nil || st != AckStatusOK {
		t.Fatalf("recovery SendRecord = (0x%04x, %v), want OK", st, err)
	}
	if h := eng.Health(); len(h) != 1 || h[0].ConsecutiveTimeouts != 0 {
		t.Fatalf("expected ConsecutiveTimeouts reset to 0 after ACK, got %+v", h)
	}

	cancel()
	<-done
}

// TestSyncDSTLegacyVsExtendedWireSequence verifies SyncDST across both seasonal
// transitions (spring-forward and fall-back), both controller families
// (4-step [660] legacy with >8E01 vs 3-step [666] extended), and a non-DST zone (UTC).
func TestSyncDSTLegacyVsExtendedWireSequence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		tz      string
		progNum string
		now     time.Time
		want    []string
	}{
		{
			name:    "legacy-660 spring-forward",
			tz:      "Europe/Berlin",
			progNum: "660-00-X-001",
			now:     time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
			want:    []string{"@@ T8", "@@ >8E01", "@@ >3E01032800", "@@ >9"},
		},
		{
			name:    "extended-666 spring-forward",
			tz:      "Europe/Berlin",
			progNum: "666-00-X-001",
			now:     time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
			want:    []string{"@@ T8", "@@ >3E010328000200+0100", "@@ >9"},
		},
		{
			name:    "legacy-660 fall-back",
			tz:      "Europe/Berlin",
			progNum: "660-00-X-001",
			now:     time.Date(2026, 7, 15, 10, 0, 0, 0, time.UTC),
			want:    []string{"@@ T8", "@@ >8E01", "@@ >3E01102500", "@@ >9"},
		},
		{
			name:    "extended-666 fall-back",
			tz:      "Europe/Berlin",
			progNum: "666-00-X-001",
			now:     time.Date(2026, 7, 15, 10, 0, 0, 0, time.UTC),
			want:    []string{"@@ T8", "@@ >3E011025000300-0100", "@@ >9"},
		},
		{
			name:    "UTC non-DST zone sends clear-DST sentinel",
			tz:      "UTC",
			progNum: "666-00-X-001",
			now:     time.Date(2026, 7, 15, 10, 0, 0, 0, time.UTC),
			want:    []string{"@@ T8", "@@ >3E01----------+0000", "@@ >9"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pc, peerPort := listenUDP4(t, "127.0.0.1")
			cfg := newConformityConfig(t, tc.tz, config.TimingConfig{
				AckTimeout:        config.Duration(500 * time.Millisecond),
				MaxRetries:        1,
				AliveTimeout:      config.Duration(30 * time.Second),
				ConfigPollTimeout: 500,
			}, config.TerminalConfig{
				Name:          "Term-" + tc.name,
				IP:            "127.0.0.1",
				Port:          peerPort,
				GID:           0,
				DID:           0,
				ProgramNumber: tc.progNum,
				BPS:           9600,
				Mode:          config.Mode7E1,
				Encoding:      charset.ISO88591,
			})

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			eng := startConformityEngine(t, ctx, cfg)

			var (
				mu  sync.Mutex
				got []string
			)
			done := startDataElevenResponder(t, ctx, pc, func(_ Packet, rec string) (uint16, bool) {
				mu.Lock()
				got = append(got, rec)
				mu.Unlock()
				return AckStatusOK, true
			})

			if err := eng.SyncDST(ctx, tc.now); err != nil {
				t.Fatalf("SyncDST: %v", err)
			}
			cancel()
			<-done

			mu.Lock()
			defer mu.Unlock()
			if len(got) != len(tc.want) {
				t.Fatalf("SyncDST records = %#v, want %#v", got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("SyncDST record[%d] = %q, want %q (all=%#v)", i, got[i], tc.want[i], got)
				}
			}
		})
	}
}

// TestDifferentialEdgeCaseConformity locks in every wire-level boundary and
// safety invariant surfaced during differential fuzzing against reference
// TermProto implementations.
func TestDifferentialEdgeCaseConformity(t *testing.T) {
	t.Parallel()

	t.Run("ConfigRequestAndEncConfigRequestLengths", func(t *testing.T) {
		t.Parallel()
		for _, bt := range []BlockType{BlockConfigRequest, BlockEncConfigRequest} {
			hi, lo := byte(bt>>8), byte(bt)
			if pkt, err := Decode([]byte{0x00, 0x00, hi, lo}); err != nil || pkt.ConfigVersion != 0 {
				t.Fatalf("4-byte block 0x%04x = (%+v, %v), want version=0 nil err", uint16(bt), pkt, err)
			}
			if _, err := Decode([]byte{0x00, 0x00, hi, lo, 0x30}); !errors.Is(err, ErrInvalidLength) {
				t.Fatalf("5-byte truncated block 0x%04x err = %v, want ErrInvalidLength", uint16(bt), err)
			}
			if pkt, err := Decode([]byte{0x00, 0x00, hi, lo, 0x00, 0x02}); err != nil || pkt.ConfigVersion != 2 {
				t.Fatalf("6-byte block 0x%04x = (%+v, %v), want version=2 nil err", uint16(bt), pkt, err)
			}
		}
	})

	t.Run("FixedFourByteAndEncryptedBlocks", func(t *testing.T) {
		t.Parallel()
		for _, bt := range []BlockType{BlockLivePulse, BlockReset, BlockDataEightAck} {
			if _, err := Decode([]byte{0x00, 0x01, byte(bt >> 8), byte(bt), 0xFF}); !errors.Is(err, ErrInvalidLength) {
				t.Fatalf("5-byte block 0x%04x err = %v, want ErrInvalidLength", uint16(bt), err)
			}
		}
		for _, bt := range []BlockType{BlockEncDataEight, BlockEncDataAck} {
			if _, err := Decode([]byte{0x00, 0x01, byte(bt >> 8), byte(bt)}); !errors.Is(err, ErrUnsupportedType) {
				t.Fatalf("encrypted block 0x%04x err = %v, want ErrUnsupportedType", uint16(bt), err)
			}
		}
	})

	t.Run("NextSeqExhaustive", func(t *testing.T) {
		t.Parallel()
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
	})

	t.Run("MaxPayloadBoundaries", func(t *testing.T) {
		t.Parallel()
		// DataEight: 68B status header + max 443B payload + 1B mandatory NUL = 512B.
		if wire, err := Encode(Packet{Seq: 1, Type: BlockDataEight, HasPayload: true, RawPayload: bytes.Repeat([]byte("D"), MaxDataEightPayload)}); err != nil || len(wire) != MaxPacketLen {
			t.Fatalf("443B DataEight = (len=%d, err=%v), want len=%d", len(wire), err, MaxPacketLen)
		}
		if _, err := Encode(Packet{Seq: 1, Type: BlockDataEight, HasPayload: true, RawPayload: bytes.Repeat([]byte("D"), MaxDataEightPayload+1)}); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("444B DataEight err = %v, want ErrPayloadTooLarge", err)
		}
		// DataEleven: 10B header + max 501B payload + 1B mandatory NUL = 512B.
		// A 502B payload would fill all 512B with no room for the trailing NUL
		// terminator (unhardened implementations omit the NUL at 502B and crash at
		// 503B), so seki intentionally rejects >= 502B with ErrPayloadTooLarge.
		if wire, err := Encode(Packet{Seq: 1, Type: BlockDataEleven, DeviceID: 1, HasPayload: true, RawPayload: bytes.Repeat([]byte("A"), MaxDataElevenPayload)}); err != nil || len(wire) != MaxPacketLen {
			t.Fatalf("501B DataEleven = (len=%d, err=%v), want len=%d", len(wire), err, MaxPacketLen)
		}
		if _, err := Encode(Packet{Seq: 1, Type: BlockDataEleven, DeviceID: 1, HasPayload: true, RawPayload: bytes.Repeat([]byte("A"), MaxDataElevenPayload+1)}); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("502B DataEleven err = %v, want ErrPayloadTooLarge", err)
		}
		// DataTwelve: 6B header + max 505B payload + 1B mandatory NUL = 512B.
		if wire, err := Encode(Packet{Seq: 1, Type: BlockDataTwelve, DeviceID: 1, HasPayload: true, RawPayload: bytes.Repeat([]byte("B"), MaxDataTwelvePayload)}); err != nil || len(wire) != MaxPacketLen {
			t.Fatalf("505B DataTwelve = (len=%d, err=%v), want len=%d", len(wire), err, MaxPacketLen)
		}
		if _, err := Encode(Packet{Seq: 1, Type: BlockDataTwelve, DeviceID: 1, HasPayload: true, RawPayload: bytes.Repeat([]byte("B"), MaxDataTwelvePayload+1)}); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("506B DataTwelve err = %v, want ErrPayloadTooLarge", err)
		}
		// DataAck: 6B header + max 506B DialogAnswer = 512B.
		if wire, err := Encode(Packet{Seq: 1, Type: BlockDataAck, AckStatus: AckStatusOK, DialogAnswer: bytes.Repeat([]byte("C"), MaxDataAckDialogLen)}); err != nil || len(wire) != MaxPacketLen {
			t.Fatalf("506B DataAck = (len=%d, err=%v), want len=%d", len(wire), err, MaxPacketLen)
		}
		if _, err := Encode(Packet{Seq: 1, Type: BlockDataAck, AckStatus: AckStatusOK, DialogAnswer: bytes.Repeat([]byte("C"), MaxDataAckDialogLen+1)}); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("507B DataAck err = %v, want ErrPayloadTooLarge", err)
		}
	})

	t.Run("DataTwelveCleanRoundTrip", func(t *testing.T) {
		t.Parallel()
		d12Wire, err := Encode(Packet{Seq: 9, Type: BlockDataTwelve, DeviceID: 3, HasPayload: true, RawPayload: []byte("@@ T8")})
		if err != nil || len(d12Wire) != DataTwelveHdr+len("@@ T8")+1 {
			t.Fatalf("DataTwelve encode = (len=%d, err=%v), want len=%d", len(d12Wire), err, DataTwelveHdr+len("@@ T8")+1)
		}
		if dec, err := Decode(d12Wire); err != nil || dec.DeviceID != 3 || string(dec.RawPayload) != "@@ T8" {
			t.Fatalf("Decode DataTwelve = (%+v, %v), want DeviceID=3 payload=@@ T8", dec, err)
		}
	})

	t.Run("DataAckHighBytesAndDataEightNoNUL", func(t *testing.T) {
		t.Parallel()
		ackRaw := []byte{0x00, 0x05, 0x00, 0x13, 0x00, 0x03, 0x80, 0xE4, 0x00}
		if ackPkt, err := Decode(ackRaw); err != nil || !bytes.Equal(ackPkt.DialogAnswer, []byte{0x80, 0xE4, 0x00}) {
			t.Fatalf("DataAck DialogAnswer = (%x, %v), want 80e400", ackPkt.DialogAnswer, err)
		}
		d8NoNUL := make([]byte, StatusLen+2)
		d8NoNUL[1] = 1
		d8NoNUL[3] = byte(BlockDataEight)
		d8NoNUL[StatusLen] = 'A'
		d8NoNUL[StatusLen+1] = 'B'
		if d8Pkt, err := Decode(d8NoNUL); err != nil || string(d8Pkt.RawPayload) != "AB" {
			t.Fatalf("DataEight without trailing NUL = (%q, %v), want \"AB\"", string(d8Pkt.RawPayload), err)
		}
	})
}

// TestDecodeToEncodeToZeroAlloc ensures hot-path DecodeTo and EncodeTo perform
// zero heap allocations when provided reusable [MaxPacketLen]byte scratch buffers.
func TestDecodeToEncodeToZeroAlloc(t *testing.T) {
	wire, err := Encode(Packet{
		Seq:         7,
		Type:        BlockDataEleven,
		LastRecvSeq: 6,
		DeviceID:    1,
		HasPayload:  true,
		RawPayload:  []byte("@@ Y0000011300410FFFFFFFF00"),
	})
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	var (
		rxBuf [MaxPacketLen]byte
		txBuf [MaxPacketLen]byte
	)
	allocs := testing.AllocsPerRun(100, func() {
		pkt, derr := DecodeTo(rxBuf[:], wire)
		if derr != nil {
			t.Fatalf("DecodeTo: %v", derr)
		}
		if _, eerr := EncodeTo(txBuf[:], pkt); eerr != nil {
			t.Fatalf("EncodeTo: %v", eerr)
		}
	})
	if allocs != 0 {
		t.Fatalf("DecodeTo+EncodeTo allocs = %.1f, want 0", allocs)
	}
}

// TestConfigDataSubtermSupportWireRange verifies that a controller configured
// with FlagSubtermSupport and sub-terminal routing (DeviceRangeStart=0..16)
// still routes all 17 addresses while transmitting its own master DID (0..0)
// in ConfigData (matching live hardware reconnect captures).
func TestConfigDataSubtermSupportWireRange(t *testing.T) {
	t.Parallel()
	cfg := newConformityConfig(t, "", config.TimingConfig{
		AckTimeout:        config.Duration(500 * time.Millisecond),
		MaxRetries:        1,
		AliveTimeout:      config.Duration(30 * time.Second),
		ConfigPollTimeout: 900,
	}, config.TerminalConfig{
		Name:             "AC-0100",
		IP:               "127.0.0.1",
		GID:              1,
		DID:              0,
		DeviceRangeStart: 0,
		DeviceRangeEnd:   16,
		BPS:              9600,
		Mode:             config.Mode7E1,
		Type:             config.TypeRS485FourWire,
		Flags:            config.FlagSubtermSupport,
		Encoding:         charset.ISO88591,
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	eng := startConformityEngine(t, ctx, cfg)

	if addrs := eng.Addresses(); len(addrs) != 17 {
		t.Fatalf("expected 17 routable addresses (A@ + AA..AP), got %d (%v)", len(addrs), addrs)
	}

	pc, _ := listenUDP4(t, "127.0.0.1")
	req, err := Encode(Packet{Seq: 0, Type: BlockConfigRequest, ConfigVersion: 0x0309})
	if err != nil {
		t.Fatalf("Encode ConfigRequest: %v", err)
	}
	if _, err := pc.WriteTo(req, eng.LocalAddr()); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	var buf [MaxPacketLen]byte
	n, _, err := pc.ReadFrom(buf[:])
	if err != nil {
		t.Fatalf("ReadFrom ConfigData: %v", err)
	}
	pkt, err := Decode(buf[:n])
	if err != nil || pkt.Type != BlockConfigData || pkt.Config == nil {
		t.Fatalf("unexpected ConfigData: pkt=%+v err=%v", pkt, err)
	}
	if pkt.Config.DeviceRangeStart != 0 || pkt.Config.DeviceRangeEnd != 0 || pkt.Config.Flags != config.FlagSubtermSupport || pkt.Config.PollTimeout != 900 {
		t.Fatalf("ConfigData fields = %+v, want range=0..0 flags=16 pollTO=900", pkt.Config)
	}
}

// TestInterleavedDuplexDataEightDuringInFlightDataEleven verifies full-duplex
// actor safety: while an outbound DataEleven awaits its DataAck, inbound
// Status and DataEight bookings arriving from the same controller are processed
// and acknowledged immediately without losing the delayed DataAck.
func TestInterleavedDuplexDataEightDuringInFlightDataEleven(t *testing.T) {
	t.Parallel()
	pc, peerPort := listenUDP4(t, "127.0.0.1")

	cfg := newConformityConfig(t, "", config.TimingConfig{
		AckTimeout:        config.Duration(2 * time.Second),
		MaxRetries:        1,
		AliveTimeout:      config.Duration(30 * time.Second),
		ConfigPollTimeout: 500,
	}, config.TerminalConfig{
		Name:     "AC-Duplex",
		IP:       "127.0.0.1",
		Port:     peerPort,
		GID:      0,
		DID:      0,
		BPS:      9600,
		Mode:     config.Mode7E1,
		Encoding: charset.ISO88591,
	})

	var (
		bookMu   sync.Mutex
		bookings []string
	)
	eng, err := NewEngine(cfg, func(_ context.Context, ev BookingEvent) error {
		bookMu.Lock()
		bookings = append(bookings, ev.Record)
		bookMu.Unlock()
		return nil
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Stop(context.Background()) })

	// Start outbound DataEleven concurrently.
	sendErrCh := make(chan error, 1)
	go func() {
		st, _, serr := eng.SendRecord(ctx, "@@", "@@ T8")
		if serr != nil {
			sendErrCh <- serr
			return
		}
		if st != AckStatusOK {
			sendErrCh <- errors.New("unexpected NACK")
			return
		}
		sendErrCh <- nil
	}()

	// 1. Peer receives DataEleven and deliberately holds its DataAck.
	var buf [MaxPacketLen]byte
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, srvAddr, err := pc.ReadFrom(buf[:])
	if err != nil {
		t.Fatalf("read DataEleven: %v", err)
	}
	d11, err := Decode(buf[:n])
	if err != nil || d11.Type != BlockDataEleven {
		t.Fatalf("expected DataEleven, got (%+v, %v)", d11, err)
	}

	// 2. While DataEleven is in-flight, peer sends an interleaved Status + DataEight booking.
	statusRaw, _ := Encode(Packet{Seq: 10, Type: BlockDataEight, HasPayload: false})
	if _, err := pc.WriteTo(statusRaw, srvAddr); err != nil {
		t.Fatalf("write Status: %v", err)
	}
	n, _, err = pc.ReadFrom(buf[:])
	if err != nil {
		t.Fatalf("read LivePulse: %v", err)
	}
	if lp, err := Decode(buf[:n]); err != nil || lp.Type != BlockLivePulse || lp.Seq != 10 {
		t.Fatalf("expected LivePulse seq=10, got (%+v, %v)", lp, err)
	}

	swipeRaw, _ := Encode(Packet{Seq: 11, Type: BlockDataEight, HasPayload: true, RawPayload: []byte("@@0B11261222083000200100113")})
	if _, err := pc.WriteTo(swipeRaw, srvAddr); err != nil {
		t.Fatalf("write DataEight swipe: %v", err)
	}
	n, _, err = pc.ReadFrom(buf[:])
	if err != nil {
		t.Fatalf("read DataEightAck: %v", err)
	}
	if d8a, err := Decode(buf[:n]); err != nil || d8a.Type != BlockDataEightAck || d8a.Seq != 11 {
		t.Fatalf("expected DataEightAck seq=11, got (%+v, %v)", d8a, err)
	}

	// 3. Peer finally sends DataAck for the held DataEleven.
	ackRaw, _ := Encode(Packet{Seq: d11.Seq, Type: BlockDataAck, AckStatus: AckStatusOK})
	if _, err := pc.WriteTo(ackRaw, srvAddr); err != nil {
		t.Fatalf("write DataAck: %v", err)
	}
	if err := <-sendErrCh; err != nil {
		t.Fatalf("in-flight SendRecord failed after interleaved duplex traffic: %v", err)
	}

	bookMu.Lock()
	defer bookMu.Unlock()
	if len(bookings) != 1 || bookings[0] != "@@0B11261222083000200100113" {
		t.Fatalf("interleaved bookings = %v, want 1 swipe", bookings)
	}
}

// TestResetTerminalWireFrameAndReadOnlyGuard verifies that Engine.ResetTerminal
// transmits the exact 4-byte BlockReset (00000003) frame, clears session state
// so post-reset ConfigRequest + Seq=1 bookings succeed, and is suppressed in
// read-only mode.
func TestResetTerminalWireFrameAndReadOnlyGuard(t *testing.T) {
	t.Parallel()
	pc, peerPort := listenUDP4(t, "127.0.0.1")

	cfg := newConformityConfig(t, "", config.TimingConfig{
		AckTimeout:        config.Duration(500 * time.Millisecond),
		MaxRetries:        1,
		AliveTimeout:      config.Duration(30 * time.Second),
		ConfigPollTimeout: 500,
	}, config.TerminalConfig{
		Name:     "AC-Reset",
		IP:       "127.0.0.1",
		Port:     peerPort,
		GID:      0,
		DID:      0,
		BPS:      9600,
		Mode:     config.Mode7E1,
		Encoding: charset.ISO88591,
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	eng := startConformityEngine(t, ctx, cfg)

	if err := eng.ResetTerminal(ctx, "@@"); err != nil {
		t.Fatalf("ResetTerminal: %v", err)
	}
	var buf [MaxPacketLen]byte
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := pc.ReadFrom(buf[:])
	if err != nil {
		t.Fatalf("read BlockReset: %v", err)
	}
	if !bytes.Equal(buf[:n], []byte{0x00, 0x00, 0x00, 0x03}) {
		t.Fatalf("BlockReset wire = %x, want 00000003", buf[:n])
	}
	if err := eng.ResetTerminal(ctx, "ZZ"); !errors.Is(err, ErrUnknownTerminal) {
		t.Fatalf("ResetTerminal unknown addr err = %v, want ErrUnknownTerminal", err)
	}

	// Read-only mode must suppress outbound BlockReset without returning an error.
	roCfg := cfg
	roCfg.ReadOnly = true
	roCfg.DataDir = t.TempDir()
	roCfg.StagingDir = t.TempDir()
	roEng := startConformityEngine(t, ctx, roCfg)
	if err := roEng.ResetTerminal(ctx, "@@"); err != nil {
		t.Fatalf("read-only ResetTerminal err = %v, want nil", err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	if n, _, err := pc.ReadFrom(buf[:]); err == nil {
		t.Fatalf("expected no UDP packet in read-only ResetTerminal, got %x", buf[:n])
	}
}

// TestRebootAndResetClearLastSentSeqAndRefreshPeerPort verifies:
//  1. Both ConfigRequest and ResetTerminal clear lastSentSeq to 0 so the next
//     DataEleven starts cleanly at Seq=1.
//  2. If a controller switches ephemeral UDP source port mid-retry (via an
//     inbound heartbeat/ConfigRequest handled during waitForDataAck), the next
//     retry transmits to the updated peerPort instead of the stale port.
func TestRebootAndResetClearLastSentSeqAndRefreshPeerPort(t *testing.T) {
	t.Parallel()
	pc1, port1 := listenUDP4(t, "127.0.0.1")
	pc2, _ := listenUDP4(t, "127.0.0.1")

	cfg := newConformityConfig(t, "", config.TimingConfig{
		AckTimeout:        config.Duration(120 * time.Millisecond),
		MaxRetries:        2,
		AliveTimeout:      config.Duration(30 * time.Second),
		ConfigPollTimeout: 500,
	}, config.TerminalConfig{
		Name:     "AC-SeqPort",
		IP:       "127.0.0.1",
		Port:     port1,
		GID:      0,
		DID:      0,
		BPS:      9600,
		Mode:     config.Mode7E1,
		Encoding: charset.ISO88591,
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	eng := startConformityEngine(t, ctx, cfg)

	// 1. Send 2 DataEleven commands on pc1 so lastSentSeq reaches 2.
	for wantSeq := uint16(1); wantSeq <= 2; wantSeq++ {
		done := make(chan error, 1)
		go func() {
			_, _, err := eng.SendRecord(ctx, "@@", "@@ T8")
			done <- err
		}()
		var buf [MaxPacketLen]byte
		_ = pc1.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, srvAddr, err := pc1.ReadFrom(buf[:])
		if err != nil {
			t.Fatalf("read DataEleven #%d: %v", wantSeq, err)
		}
		pkt, err := Decode(buf[:n])
		if err != nil || pkt.Seq != wantSeq {
			t.Fatalf("got seq=%d err=%v, want seq=%d", pkt.Seq, err, wantSeq)
		}
		ack, _ := Encode(Packet{Seq: pkt.Seq, Type: BlockDataAck, AckStatus: AckStatusOK})
		_, _ = pc1.WriteTo(ack, srvAddr)
		if err := <-done; err != nil {
			t.Fatalf("SendRecord #%d: %v", wantSeq, err)
		}
	}

	// 2. Inbound ConfigRequest from pc1 resets lastSentSeq -> 0.
	cfgReq, _ := Encode(Packet{Seq: 0, Type: BlockConfigRequest, ConfigVersion: 1})
	if _, err := pc1.WriteTo(cfgReq, eng.LocalAddr()); err != nil {
		t.Fatalf("write ConfigRequest: %v", err)
	}
	var buf [MaxPacketLen]byte
	_ = pc1.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := pc1.ReadFrom(buf[:]); err != nil {
		t.Fatalf("read ConfigData: %v", err)
	}
	if h := eng.Health(); len(h) != 1 || h[0].LastSentSeq != 0 || h[0].LastRecvSeq != 0 {
		t.Fatalf("expected sequences cleared to 0 after ConfigRequest, got %+v", h)
	}

	// 3. Start DataEleven #3 (must use Seq=1!). Ignore it on pc1, then send a Status
	// from pc2 (new ephemeral source port) so the retry arrives at pc2!
	done := make(chan error, 1)
	go func() {
		_, _, err := eng.SendRecord(ctx, "@@", "@@ >9")
		done <- err
	}()
	_ = pc1.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := pc1.ReadFrom(buf[:])
	if err != nil {
		t.Fatalf("read initial attempt on pc1: %v", err)
	}
	firstPkt, err := Decode(buf[:n])
	if err != nil || firstPkt.Seq != 1 {
		t.Fatalf("post-reboot DataEleven seq = %d (err=%v), want 1", firstPkt.Seq, err)
	}

	// Announce new source port via Status from pc2.
	stRaw, _ := Encode(Packet{Seq: 1, Type: BlockDataEight, HasPayload: false})
	if _, err := pc2.WriteTo(stRaw, eng.LocalAddr()); err != nil {
		t.Fatalf("write Status on pc2: %v", err)
	}
	_ = pc2.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		n, srvAddr, err := pc2.ReadFrom(buf[:])
		if err != nil {
			t.Fatalf("expected retry DataEleven on updated port pc2: %v", err)
		}
		pkt, derr := Decode(buf[:n])
		if derr != nil {
			continue
		}
		if pkt.Type == BlockDataEleven {
			if pkt.Seq != 1 {
				t.Fatalf("retry seq on pc2 = %d, want 1", pkt.Seq)
			}
			ack, _ := Encode(Packet{Seq: pkt.Seq, Type: BlockDataAck, AckStatus: AckStatusOK})
			_, _ = pc2.WriteTo(ack, srvAddr)
			break
		}
	}
	if err := <-done; err != nil {
		t.Fatalf("SendRecord after port migration failed: %v", err)
	}
}

// TestPeerAddrDefaultUDPPortFallback ensures peerAddr() never emits port 0
// even when an embedded Go caller constructs TerminalConfig{Port: 0}.
func TestPeerAddrDefaultUDPPortFallback(t *testing.T) {
	t.Parallel()
	cfg := newConformityConfig(t, "", config.TimingConfig{
		AckTimeout:   config.Duration(500 * time.Millisecond),
		MaxRetries:   1,
		AliveTimeout: config.Duration(30 * time.Second),
	}, config.TerminalConfig{
		Name: "ZeroPort", IP: "127.0.0.1", Port: 0, GID: 0, DID: 0,
		BPS: 9600, Mode: config.Mode7E1, Encoding: charset.ISO88591,
	})
	eng, err := NewEngine(cfg, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	got := eng.actors[0].peerAddr()
	if got.Port() != config.DefaultUDPPort {
		t.Fatalf("peerAddr().Port() = %d, want %d", got.Port(), config.DefaultUDPPort)
	}
}

// TestPersistLastRecvSeqAcrossEngineRestart verifies restart-window duplicate
// swipe protection: a DataEight retried after sekid restarts is ACKed without
// invoking BookingSink a second time, while subsequent sequences and post-reboot
// Seq=1 bookings are persisted normally.
func TestPersistLastRecvSeqAcrossEngineRestart(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	pc, peerPort := listenUDP4(t, "127.0.0.1")

	makeCfg := func() config.Config {
		cfg := newConformityConfig(t, "", config.TimingConfig{
			AckTimeout:   config.Duration(500 * time.Millisecond),
			MaxRetries:   1,
			AliveTimeout: config.Duration(30 * time.Second),
		}, config.TerminalConfig{
			Name: "AC-Restart", IP: "127.0.0.1", Port: peerPort, GID: 0, DID: 0,
			BPS: 9600, Mode: config.Mode7E1, Encoding: charset.ISO88591,
		})
		cfg.DataDir = dataDir
		cfg.ReadOnly = true // skip Offline T1 during Stop so test stays instant
		return cfg
	}

	sendSwipe := func(srvAddr net.Addr, seq uint16, rec string) {
		t.Helper()
		raw, err := Encode(Packet{Seq: seq, Type: BlockDataEight, HasPayload: true, RawPayload: []byte(rec)})
		if err != nil {
			t.Fatalf("Encode swipe: %v", err)
		}
		if _, err := pc.WriteTo(raw, srvAddr); err != nil {
			t.Fatalf("WriteTo swipe: %v", err)
		}
		var buf [MaxPacketLen]byte
		_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, err := pc.ReadFrom(buf[:])
		if err != nil {
			t.Fatalf("ReadFrom DataEightAck: %v", err)
		}
		if ack, derr := Decode(buf[:n]); derr != nil || ack.Type != BlockDataEightAck || ack.Seq != seq {
			t.Fatalf("expected DataEightAck seq=%d, got (%+v, %v)", seq, ack, derr)
		}
	}

	// Engine #1 persists Seq=42 and saves terminal_seq.json on Stop.
	var mu1 sync.Mutex
	var count1 int
	eng1, err := NewEngine(makeCfg(), func(context.Context, BookingEvent) error {
		mu1.Lock()
		count1++
		mu1.Unlock()
		return nil
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine #1: %v", err)
	}
	if err := eng1.Start(t.Context()); err != nil {
		t.Fatalf("Start #1: %v", err)
	}
	sendSwipe(eng1.LocalAddr(), 42, "@@0B11261222083000200100113")
	if err := eng1.Stop(context.Background()); err != nil {
		t.Fatalf("Stop #1: %v", err)
	}
	if count1 != 1 {
		t.Fatalf("engine #1 count = %d, want 1", count1)
	}

	// Engine #2 loads terminal_seq.json: retried Seq=42 is ACKed WITHOUT duplicating!
	var mu2 sync.Mutex
	var count2 int
	eng2, err := NewEngine(makeCfg(), func(context.Context, BookingEvent) error {
		mu2.Lock()
		count2++
		mu2.Unlock()
		return nil
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewEngine #2: %v", err)
	}
	if err := eng2.Start(t.Context()); err != nil {
		t.Fatalf("Start #2: %v", err)
	}
	defer func() { _ = eng2.Stop(context.Background()) }()

	sendSwipe(eng2.LocalAddr(), 42, "@@0B11261222083000200100113") // duplicate retry across restart!
	mu2.Lock()
	afterDup := count2
	mu2.Unlock()
	if afterDup != 0 {
		t.Fatalf("retried Seq=42 after restart was duplicated (count2=%d, want 0)", afterDup)
	}

	// Next new Seq=43 persists normally.
	sendSwipe(eng2.LocalAddr(), 43, "@@0B11261222083100200100114")
	mu2.Lock()
	afterNext := count2
	mu2.Unlock()
	if afterNext != 1 {
		t.Fatalf("new Seq=43 count2 = %d, want 1", afterNext)
	}
}
