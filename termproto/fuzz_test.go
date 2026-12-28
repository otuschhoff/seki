package termproto

import (
	"bytes"
	"testing"
)

func FuzzDecodeAndRoundTrip(f *testing.F) {
	seeds := []Packet{
		{Seq: 0, Type: BlockLivePulse},
		{Seq: 0, Type: BlockConfigRequest, ConfigVersion: 1},
		{Seq: 0, Type: BlockConfigData, Config: &ConfigData{BPS: 2, Mode: 123, InterfaceType: 1, Flags: 16, PollTimeout: 500}},
		{Seq: 1, Type: BlockDataEight, HasPayload: true, RawPayload: []byte("@@0B11261218083000200100113")},
		{Seq: 1, Type: BlockDataEightAck},
		{Seq: 2, Type: BlockDataEleven, LastRecvSeq: 1, DeviceID: 0, HasPayload: true, RawPayload: []byte("@@ T8")},
		{Seq: 2, Type: BlockDataAck, AckStatus: AckStatusOK},
		{Seq: 2, Type: BlockDataAck, AckStatus: AckStatusNACK},
	}
	for _, p := range seeds {
		if raw, err := Encode(p); err == nil {
			f.Add(raw)
		}
	}
	f.Add([]byte{})
	f.Add([]byte{0x00, 0x01, 0x00, 0x08})

	f.Fuzz(func(t *testing.T, data []byte) {
		var rxBuf [MaxPacketLen]byte
		pkt, err := DecodeTo(rxBuf[:], data)
		if err != nil {
			return
		}
		var txBuf [MaxPacketLen]byte
		reencoded, err := EncodeTo(txBuf[:], pkt)
		if err != nil {
			return
		}
		// Re-decoding our own encoded output must always succeed and produce identical wire bytes.
		var rxBuf2 [MaxPacketLen]byte
		pkt2, err := DecodeTo(rxBuf2[:], reencoded)
		if err != nil {
			t.Fatalf("DecodeTo(EncodeTo(pkt)) failed: %v", err)
		}
		var txBuf2 [MaxPacketLen]byte
		reencoded2, err := EncodeTo(txBuf2[:], pkt2)
		if err != nil {
			t.Fatalf("second EncodeTo failed: %v", err)
		}
		if !bytes.Equal(reencoded, reencoded2) {
			t.Fatalf("non-idempotent re-encode:\n first:  %x\n second: %x", reencoded, reencoded2)
		}
	})
}
