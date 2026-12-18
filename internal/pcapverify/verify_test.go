package pcapverify

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/otuschhoff/seki/internal/TermProto"
)

func buildSyntheticPCAP(t *testing.T, udpPayloads [][]byte, port uint16) []byte {
	t.Helper()
	var buf bytes.Buffer
	// 24-byte classic little-endian pcap global header
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0xa1b2c3d4))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(4))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(65535))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(1)) // Ethernet

	for _, payload := range udpPayloads {
		var pkt bytes.Buffer
		// 14-byte Ethernet header (IPv4 0x0800)
		pkt.Write(make([]byte, 12))
		_ = binary.Write(&pkt, binary.BigEndian, uint16(0x0800))
		// 20-byte IPv4 header (proto=17 UDP)
		ip := make([]byte, 20)
		ip[0] = 0x45
		binary.BigEndian.PutUint16(ip[2:4], uint16(20+8+len(payload)))
		ip[9] = 17
		pkt.Write(ip)
		// 8-byte UDP header
		_ = binary.Write(&pkt, binary.BigEndian, port)
		_ = binary.Write(&pkt, binary.BigEndian, port)
		_ = binary.Write(&pkt, binary.BigEndian, uint16(8+len(payload)))
		_ = binary.Write(&pkt, binary.BigEndian, uint16(0))
		pkt.Write(payload)

		frame := pkt.Bytes()
		// 16-byte pcap packet header
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(frame)))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(frame)))
		buf.Write(frame)
	}
	return buf.Bytes()
}

func TestVerifyBytes(t *testing.T) {
	t.Parallel()
	p1, _ := TermProto.Encode(TermProto.Packet{Seq: 1, Type: TermProto.BlockConfigRequest, ConfigVersion: 1})
	p2, _ := TermProto.Encode(TermProto.Packet{Seq: 2, Type: TermProto.BlockDataEight, HasPayload: true, RawPayload: []byte("@@ B0000113")})
	p3, _ := TermProto.Encode(TermProto.Packet{Seq: 2, Type: TermProto.BlockDataEightAck})
	p4, _ := TermProto.Encode(TermProto.Packet{Seq: 3, Type: TermProto.BlockDataEleven, LastRecvSeq: 2, DeviceID: 0, HasPayload: true, RawPayload: []byte("@@ Y00000113")})
	p5, _ := TermProto.Encode(TermProto.Packet{Seq: 3, Type: TermProto.BlockDataAck, AckStatus: 0})

	pcapBytes := buildSyntheticPCAP(t, [][]byte{p1, p2, p3, p4, p5}, 30464)
	rep, err := VerifyBytes(pcapBytes, 30464)
	if err != nil {
		t.Fatalf("VerifyBytes failed: %v", err)
	}
	if rep.UDPMatched != 5 || rep.DecodedOK != 5 || rep.RoundTripExact != 5 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if len(rep.DecodeErrors) != 0 || len(rep.Mismatches) != 0 {
		t.Fatalf("unexpected errors: decode=%v mismatch=%v", rep.DecodeErrors, rep.Mismatches)
	}
}
