package pcapverify

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otuschhoff/seki/termproto"
)

func buildIPv4UDPPacket(payload []byte, srcPort, dstPort uint16, fragField uint16, ethPad int) []byte {
	totalLen := ipv4MinHdrLen + udpHdrLen + len(payload)
	pkt := make([]byte, 0, totalLen+ethPad)
	ip := make([]byte, ipv4MinHdrLen)
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:4], uint16(totalLen))
	binary.BigEndian.PutUint16(ip[6:8], fragField)
	ip[9] = ipProtoUDP
	pkt = append(pkt, ip...)

	udp := make([]byte, udpHdrLen)
	binary.BigEndian.PutUint16(udp[0:2], srcPort)
	binary.BigEndian.PutUint16(udp[2:4], dstPort)
	binary.BigEndian.PutUint16(udp[4:6], uint16(udpHdrLen+len(payload)))
	pkt = append(pkt, udp...)
	pkt = append(pkt, payload...)
	if ethPad > 0 {
		pkt = append(pkt, make([]byte, ethPad)...)
	}
	return pkt
}

func buildIPv6UDPPacket(payload []byte, srcPort, dstPort uint16) []byte {
	pkt := make([]byte, 0, ipv6HdrLen+udpHdrLen+len(payload))
	ip := make([]byte, ipv6HdrLen)
	ip[0] = 0x60
	binary.BigEndian.PutUint16(ip[4:6], uint16(udpHdrLen+len(payload)))
	ip[6] = ipProtoUDP
	pkt = append(pkt, ip...)

	udp := make([]byte, udpHdrLen)
	binary.BigEndian.PutUint16(udp[0:2], srcPort)
	binary.BigEndian.PutUint16(udp[2:4], dstPort)
	binary.BigEndian.PutUint16(udp[4:6], uint16(udpHdrLen+len(payload)))
	pkt = append(pkt, udp...)
	pkt = append(pkt, payload...)
	return pkt
}

func wrapEthernet(etherType uint16, vlanTypes []uint16, inner []byte) []byte {
	var buf bytes.Buffer
	buf.Write(make([]byte, 12))
	if len(vlanTypes) == 0 {
		_ = binary.Write(&buf, binary.BigEndian, etherType)
	} else {
		_ = binary.Write(&buf, binary.BigEndian, vlanTypes[0])
		for i := range vlanTypes {
			_ = binary.Write(&buf, binary.BigEndian, uint16(100+i))
			nextET := etherType
			if i+1 < len(vlanTypes) {
				nextET = vlanTypes[i+1]
			}
			_ = binary.Write(&buf, binary.BigEndian, nextET)
		}
	}
	buf.Write(inner)
	return buf.Bytes()
}

func buildPCAPWithFrames(t *testing.T, bo binary.ByteOrder, magic uint32, linkType uint32, frames [][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, magic)
	_ = binary.Write(&buf, bo, uint16(2))
	_ = binary.Write(&buf, bo, uint16(4))
	_ = binary.Write(&buf, bo, int32(0))
	_ = binary.Write(&buf, bo, uint32(0))
	_ = binary.Write(&buf, bo, uint32(65535))
	_ = binary.Write(&buf, bo, linkType)
	for _, frame := range frames {
		_ = binary.Write(&buf, bo, uint32(0))
		_ = binary.Write(&buf, bo, uint32(0))
		_ = binary.Write(&buf, bo, uint32(len(frame)))
		_ = binary.Write(&buf, bo, uint32(len(frame)))
		buf.Write(frame)
	}
	return buf.Bytes()
}

func buildPCAPNGBlock(bo binary.ByteOrder, blockType uint32, body []byte) []byte {
	pad := (4 - (len(body) % 4)) % 4
	totalLen := uint32(12 + len(body) + pad)
	var buf bytes.Buffer
	_ = binary.Write(&buf, bo, blockType)
	_ = binary.Write(&buf, bo, totalLen)
	buf.Write(body)
	buf.Write(make([]byte, pad))
	_ = binary.Write(&buf, bo, totalLen)
	return buf.Bytes()
}

func buildPCAPNGCapture(bo binary.ByteOrder, linkType uint16, epbFrames, spbFrames [][]byte) []byte {
	var out bytes.Buffer
	// Section Header Block: byte-order magic (0x1a2b3c4d in bo) + v1.0 + sectionLen=-1
	var shb bytes.Buffer
	_ = binary.Write(&shb, bo, uint32(pcapngByteOrderLE))
	_ = binary.Write(&shb, bo, uint16(1))
	_ = binary.Write(&shb, bo, uint16(0))
	_ = binary.Write(&shb, bo, int64(-1))
	out.Write(buildPCAPNGBlock(bo, pcapngSHBMagic, shb.Bytes()))

	// Interface Description Block
	var idb bytes.Buffer
	_ = binary.Write(&idb, bo, linkType)
	_ = binary.Write(&idb, bo, uint16(0))
	_ = binary.Write(&idb, bo, uint32(65535))
	out.Write(buildPCAPNGBlock(bo, pcapngIDBType, idb.Bytes()))

	for _, fr := range epbFrames {
		var epb bytes.Buffer
		_ = binary.Write(&epb, bo, uint32(0)) // iface 0
		_ = binary.Write(&epb, bo, uint32(0)) // ts high
		_ = binary.Write(&epb, bo, uint32(0)) // ts low
		_ = binary.Write(&epb, bo, uint32(len(fr)))
		_ = binary.Write(&epb, bo, uint32(len(fr)))
		epb.Write(fr)
		out.Write(buildPCAPNGBlock(bo, pcapngEPBType, epb.Bytes()))
	}
	for _, fr := range spbFrames {
		var spb bytes.Buffer
		_ = binary.Write(&spb, bo, uint32(len(fr)))
		spb.Write(fr)
		out.Write(buildPCAPNGBlock(bo, pcapngSPBType, spb.Bytes()))
	}
	return out.Bytes()
}

func buildSyntheticPCAP(t *testing.T, udpPayloads [][]byte, port uint16) []byte {
	t.Helper()
	frames := make([][]byte, 0, len(udpPayloads))
	for _, payload := range udpPayloads {
		frames = append(frames, wrapEthernet(etherTypeIPv4, nil, buildIPv4UDPPacket(payload, port, port, 0, 0)))
	}
	return buildPCAPWithFrames(t, binary.LittleEndian, pcapMagicLE, linkTypeEthernet, frames)
}

func TestVerifyBytes(t *testing.T) {
	t.Parallel()
	p1, _ := termproto.Encode(termproto.Packet{Seq: 1, Type: termproto.BlockConfigRequest, ConfigVersion: 1})
	p2, _ := termproto.Encode(termproto.Packet{Seq: 2, Type: termproto.BlockDataEight, HasPayload: true, RawPayload: []byte("@@ B0000113")})
	p3, _ := termproto.Encode(termproto.Packet{Seq: 2, Type: termproto.BlockDataEightAck})
	p4, _ := termproto.Encode(termproto.Packet{Seq: 3, Type: termproto.BlockDataEleven, LastRecvSeq: 2, DeviceID: 0, HasPayload: true, RawPayload: []byte("@@ Y00000113")})
	p5, _ := termproto.Encode(termproto.Packet{Seq: 3, Type: termproto.BlockDataAck, AckStatus: termproto.AckStatusOK})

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

func TestPCAPAndPCAPNGFormatsAndLinkTypesConformity(t *testing.T) {
	t.Parallel()
	const port uint16 = 30464
	p1, err := termproto.Encode(termproto.Packet{Seq: 1, Type: termproto.BlockDataEight, HasPayload: true, RawPayload: []byte("@@ B0000113")})
	if err != nil {
		t.Fatalf("Encode p1: %v", err)
	}
	p2, err := termproto.Encode(termproto.Packet{Seq: 2, Type: termproto.BlockDataAck, AckStatus: termproto.AckStatusOK})
	if err != nil {
		t.Fatalf("Encode p2: %v", err)
	}

	// 1. Classic Big-Endian PCAP + stacked 802.1ad QinQ + 802.1Q VLAN + trailing Ethernet padding + IPv6.
	ethQinQ := wrapEthernet(etherTypeIPv4, []uint16{etherTypeVLAN8021AD, etherTypeVLAN8021Q}, buildIPv4UDPPacket(p1, 12345, port, 0, 14))
	ethIPv6 := wrapEthernet(etherTypeIPv6, nil, buildIPv6UDPPacket(p2, port, 54321))
	// Non-initial IPv4 fragment (frag offset = 8) must be skipped safely!
	ethFrag := wrapEthernet(etherTypeIPv4, nil, buildIPv4UDPPacket(p1, port, port, 8, 0))
	// Wrong UDP port must be skipped.
	ethWrongPort := wrapEthernet(etherTypeIPv4, nil, buildIPv4UDPPacket(p1, 9999, 8888, 0, 0))
	// Corrupt TermProto payload on targetPort should be recorded in DecodeErrors.
	ethCorrupt := wrapEthernet(etherTypeIPv4, nil, buildIPv4UDPPacket([]byte{0x01, 0x02}, port, port, 0, 0))

	bePCAP := buildPCAPWithFrames(t, binary.BigEndian, pcapMagicBE, linkTypeEthernet, [][]byte{
		ethQinQ, ethIPv6, ethFrag, ethWrongPort, ethCorrupt,
	})
	rep, decoded, err := VerifyAndDecodeBytes(bePCAP, port)
	if err != nil {
		t.Fatalf("VerifyAndDecodeBytes BE PCAP: %v", err)
	}
	if rep.TotalFrames != 5 || rep.UDPMatched != 3 || rep.DecodedOK != 2 || rep.RoundTripExact != 2 || len(rep.DecodeErrors) != 1 {
		t.Fatalf("unexpected BE PCAP report: %+v", rep)
	}
	if len(decoded) != 3 || decoded[0].Payload != "@@ B0000113" || decoded[1].AckStatus != termproto.AckStatusOK || decoded[2].Error == "" {
		t.Fatalf("unexpected decoded frames: %+v", decoded)
	}

	// 2. DecodeBytes respects limit parameter.
	limited, err := DecodeBytes(bePCAP, port, 1)
	if err != nil || len(limited) != 1 || limited[0].Seq != 1 {
		t.Fatalf("DecodeBytes limit=1 got %+v err=%v", limited, err)
	}

	// 3. PCAPNG Little-Endian with Linux SLL (tcpdump -i any) EPB + SPB.
	var sllHdr [linuxSLLHdrLen]byte
	binary.BigEndian.PutUint16(sllHdr[14:16], etherTypeIPv4)
	sllFrame := append(sllHdr[:], buildIPv4UDPPacket(p1, port, port, 0, 0)...)
	ngLE := buildPCAPNGCapture(binary.LittleEndian, linkTypeLinuxSLL, [][]byte{sllFrame}, [][]byte{sllFrame})
	repNG, err := VerifyBytes(ngLE, port)
	if err != nil {
		t.Fatalf("VerifyBytes PCAPNG LE SLL: %v", err)
	}
	if repNG.TotalFrames != 2 || repNG.RoundTripExact != 2 {
		t.Fatalf("unexpected PCAPNG LE SLL report: %+v", repNG)
	}

	// 4. PCAPNG Big-Endian with Linux SLL2.
	var sll2Hdr [linuxSLL2HdrLen]byte
	binary.BigEndian.PutUint16(sll2Hdr[0:2], etherTypeIPv4)
	sll2Frame := append(sll2Hdr[:], buildIPv4UDPPacket(p2, port, port, 0, 0)...)
	ngBE := buildPCAPNGCapture(binary.BigEndian, linkTypeLinuxSLL2, [][]byte{sll2Frame}, nil)
	repNGBE, err := VerifyBytes(ngBE, port)
	if err != nil {
		t.Fatalf("VerifyBytes PCAPNG BE SLL2: %v", err)
	}
	if repNGBE.RoundTripExact != 1 {
		t.Fatalf("unexpected PCAPNG BE SLL2 report: %+v", repNGBE)
	}

	// 5. BSD Loopback (DLT_NULL) and Raw IPv4 (DLT_RAW).
	loopFrame := append([]byte{2, 0, 0, 0}, buildIPv4UDPPacket(p1, port, port, 0, 0)...)
	rawFrame := buildIPv4UDPPacket(p2, port, port, 0, 0)
	loopPCAP := buildPCAPWithFrames(t, binary.LittleEndian, pcapMagicLENano, linkTypeNull, [][]byte{loopFrame})
	if r, err := VerifyBytes(loopPCAP, port); err != nil || r.RoundTripExact != 1 {
		t.Fatalf("DLT_NULL VerifyBytes: rep=%+v err=%v", r, err)
	}
	rawPCAP := buildPCAPWithFrames(t, binary.BigEndian, pcapMagicBENano, linkTypeRaw, [][]byte{rawFrame})
	if r, err := VerifyBytes(rawPCAP, port); err != nil || r.RoundTripExact != 1 {
		t.Fatalf("DLT_RAW VerifyBytes: rep=%+v err=%v", r, err)
	}

	// 6. File APIs: VerifyFile, DecodeFile, VerifyAndDecodeFile, and missing file error.
	capturePath := filepath.Join(t.TempDir(), "test.pcapng")
	if err := os.WriteFile(capturePath, ngLE, 0o600); err != nil {
		t.Fatalf("write capture: %v", err)
	}
	if r, err := VerifyFile(capturePath, port); err != nil || r.RoundTripExact != 2 {
		t.Fatalf("VerifyFile: rep=%+v err=%v", r, err)
	}
	if dfs, err := DecodeFile(capturePath, port, 0); err != nil || len(dfs) != 2 {
		t.Fatalf("DecodeFile: len=%d err=%v", len(dfs), err)
	}
	if r, dfs, err := VerifyAndDecodeFile(capturePath, port); err != nil || r.RoundTripExact != 2 || len(dfs) != 2 {
		t.Fatalf("VerifyAndDecodeFile: rep=%+v len=%d err=%v", r, len(dfs), err)
	}
	if _, err := VerifyFile(filepath.Join(t.TempDir(), "nonexistent.pcap"), port); err == nil {
		t.Fatal("expected error for missing capture file")
	}
}

func TestMalformedCaptureRejections(t *testing.T) {
	t.Parallel()
	if _, err := VerifyBytes([]byte("short"), 30464); err == nil {
		t.Fatal("expected error for short capture")
	}
	badMagic := make([]byte, pcapGlobalHdrLen)
	binary.LittleEndian.PutUint32(badMagic[0:4], 0xdeadbeef)
	if _, err := VerifyBytes(badMagic, 30464); err == nil || !strings.Contains(err.Error(), "unrecognized") {
		t.Fatalf("expected unrecognized magic error, got %v", err)
	}

	// Truncated trailing PCAP packet header.
	truncPCAP := append(buildPCAPWithFrames(t, binary.LittleEndian, pcapMagicLE, linkTypeEthernet, nil), 1, 2, 3)
	if _, err := VerifyBytes(truncPCAP, 30464); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected ErrUnexpectedEOF on truncated PCAP header, got %v", err)
	}

	// PCAPNG trailer length mismatch.
	validNG := buildPCAPNGCapture(binary.LittleEndian, linkTypeEthernet, nil, nil)
	badTrailer := append([]byte(nil), validNG...)
	binary.LittleEndian.PutUint32(badTrailer[len(badTrailer)-4:], 9999)
	if _, err := VerifyBytes(badTrailer, 30464); err == nil || !strings.Contains(err.Error(), "trailer length mismatch") {
		t.Fatalf("expected trailer mismatch error, got %v", err)
	}

	// PCAPNG invalid byte-order magic.
	badBOM := append([]byte(nil), validNG...)
	binary.LittleEndian.PutUint32(badBOM[8:12], 0x11223344)
	if _, err := VerifyBytes(badBOM, 30464); err == nil || !strings.Contains(err.Error(), "byte-order magic") {
		t.Fatalf("expected byte-order magic error, got %v", err)
	}

	// Direct extractUDPPayload helper handles raw IPv4 fallback and rejects garbage.
	if _, ok := extractUDPPayload([]byte{0x00, 0x01}, 30464); ok {
		t.Fatal("expected garbage frame to be rejected")
	}
}
