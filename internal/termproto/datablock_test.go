package TermProto

import (
	"bytes"
	"testing"

	"github.com/otuschhoff/seki/internal/charset"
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
		tc := tc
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
