package termproto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/otuschhoff/seki/charset"
)

func TestNextSeqWrap(t *testing.T) {
	t.Parallel()
	if got := NextSeq(0); got != 1 {
		t.Fatalf("NextSeq(0)=%d, want 1", got)
	}
	if got := NextSeq(65534); got != 65535 {
		t.Fatalf("NextSeq(65534)=%d, want 65535", got)
	}
	if got := NextSeq(65535); got != 1 {
		t.Fatalf("NextSeq(65535)=%d, want 1", got)
	}
}

func TestDataBlockRoundTrip(t *testing.T) {
	t.Parallel()
	packets := []struct {
		name string
		pkt  Packet
	}{
		{"LivePulse", Packet{Seq: 42, Type: BlockLivePulse}},
		{"Reset", Packet{Seq: 0, Type: BlockReset}},
		{"DataEightAck", Packet{Seq: 1234, Type: BlockDataEightAck}},
		{"ConfigRequest-v2", Packet{Seq: 1, Type: BlockConfigRequest, ConfigVersion: 2}},
		{"ConfigData", Packet{
			Seq:  0,
			Type: BlockConfigData,
			Config: &ConfigData{
				ServerIP:         [4]byte{172, 21, 34, 88},
				GroupID:          1,
				DeviceRangeStart: 0,
				DeviceRangeEnd:   16,
				BPS:              9600,
				Mode:             120,
				InterfaceType:    3,
				Flags:            16,
				PollTimeout:      500,
			},
		}},
		{"Status-68B", Packet{Seq: 7, Type: BlockDataEight, HasPayload: false}},
		{"DataEight-Booking", Packet{
			Seq:        8,
			Type:       BlockDataEight,
			HasPayload: true,
			RawPayload: []byte("@@ B000011320261218083000"),
		}},
		{"DataEleven", Packet{
			Seq:         99,
			Type:        BlockDataEleven,
			LastRecvSeq: 8,
			DeviceID:    1,
			HasPayload:  true,
			RawPayload:  []byte("CA Y0000011300410FFFFFFFF00"),
		}},
		{"DataTwelve", Packet{
			Seq:        100,
			Type:       BlockDataTwelve,
			DeviceID:   1,
			HasPayload: true,
			RawPayload: []byte("@@ >9"),
		}},
		{"DataAck", Packet{
			Seq:          99,
			Type:         BlockDataAck,
			AckStatus:    0,
			DialogAnswer: []byte("OK"),
		}},
	}

	for _, tc := range packets {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wire, err := Encode(tc.pkt)
			if err != nil {
				t.Fatalf("Encode failed: %v", err)
			}
			decoded, err := Decode(wire)
			if err != nil {
				t.Fatalf("Decode failed: %v", err)
			}
			wire2, err := Encode(decoded)
			if err != nil {
				t.Fatalf("re-Encode failed: %v", err)
			}
			if !bytes.Equal(wire, wire2) {
				t.Fatalf("wire mismatch:\n got: %x\nwant: %x", wire2, wire)
			}
			if tc.pkt.HasPayload {
				if decoded.PayloadString(charset.ISO88591) != string(tc.pkt.RawPayload) {
					t.Fatalf("payload mismatch: got %q, want %q", decoded.PayloadString(charset.ISO88591), string(tc.pkt.RawPayload))
				}
			}
		})
	}
}

func TestDecodeToRejectsOversizedDatagrams(t *testing.T) {
	t.Parallel()

	// Exact MaxPacketLen (512 B) DataEight packet must decode cleanly into a pooled 512 B buffer.
	exact := make([]byte, MaxPacketLen)
	binary.BigEndian.PutUint16(exact[0:2], 7)
	binary.BigEndian.PutUint16(exact[2:4], uint16(BlockDataEight))
	for i := StatusLen; i < MaxPacketLen-1; i++ {
		exact[i] = 'A'
	}
	exact[MaxPacketLen-1] = 0
	var pooled [MaxPacketLen]byte
	pkt, err := DecodeTo(pooled[:0], exact)
	if err != nil || !pkt.HasPayload || len(pkt.RawPayload) != MaxDataEightPayload {
		t.Fatalf("DecodeTo(512B DataEight) = (%+v, %v), want payload len %d", pkt, err, MaxDataEightPayload)
	}

	// Any datagram > MaxPacketLen (513 B, 1500 B) must fail closed with ErrInvalidLength.
	for _, btype := range []BlockType{BlockDataEight, BlockDataEleven, BlockDataTwelve} {
		for _, sz := range []int{MaxPacketLen + 1, 1500} {
			oversized := make([]byte, sz)
			binary.BigEndian.PutUint16(oversized[0:2], 9)
			binary.BigEndian.PutUint16(oversized[2:4], uint16(btype))
			if _, derr := DecodeTo(pooled[:0], oversized); !errors.Is(derr, ErrInvalidLength) {
				t.Fatalf("DecodeTo(type=%v len=%d) err = %v, want ErrInvalidLength", btype, sz, derr)
			}
		}
	}
}
