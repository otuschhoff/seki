// Package pcapverify parses classic .pcap and .pcapng captures (pure Go, no
// libpcap/cgo) and verifies byte-for-byte TermProto UDP DataBlock round-tripping.
package pcapverify

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/termproto"
)

const (
	pcapMagicLE         = 0xa1b2c3d4
	pcapMagicLENano     = 0xa1b23c4d
	pcapMagicBE         = 0xd4c3b2a1
	pcapMagicBENano     = 0x4d3cb2a1
	pcapngSHBMagic      = 0x0a0d0d0a
	pcapngByteOrderLE   = 0x1a2b3c4d
	pcapngByteOrderBE   = 0x4d3c2b1a
	pcapngIDBType       = 0x00000001
	pcapngSPBType       = 0x00000003
	pcapngEPBType       = 0x00000006
	pcapGlobalHdrLen    = 24
	pcapPacketHdrLen    = 16
	pcapngMinBlockLen   = 12
	pcapngSHBMinLen     = 28
	pcapngIDBMinLen     = 20
	pcapngSPBHdrLen     = 12 // 8B block hdr + 4B origlen
	pcapngSPBMinLen     = pcapngSPBHdrLen + 4
	pcapngEPBHdrLen     = 28 // 8B block hdr + 4B iface + 8B ts + 4B caplen + 4B origlen
	pcapngEPBMinLen     = pcapngEPBHdrLen + 4
	pcapngBlockAlign    = 4
	linkTypeNull        = 0   // BSD/macOS loopback (4B AF header)
	linkTypeEthernet    = 1   // IEEE 802.3 Ethernet
	linkTypeRaw         = 101 // Raw IPv4/IPv6
	linkTypeLinuxSLL    = 113 // Linux cooked capture v1 (tcpdump -i any)
	linkTypeLinuxSLL2   = 276 // Linux cooked capture v2
	ethHdrLen           = 14
	vlanTagLen          = 4
	maxVLANTags         = 4
	loopbackHdrLen      = 4
	linuxSLLHdrLen      = 16
	linuxSLL2HdrLen     = 20
	ipv4MinHdrLen       = 20
	ipv6HdrLen          = 40
	udpHdrLen           = 8
	etherTypeIPv4       = 0x0800
	etherTypeIPv6       = 0x86DD
	etherTypeVLAN8021Q  = 0x8100
	etherTypeVLAN8021AD = 0x88A8
	ipProtoUDP          = 17
	ipv4FragOffsetMask  = 0x1FFF
	maxCaptureFileBytes = 512 << 20 // 512 MiB safety cap to prevent OOM on huge captures
)

// capturedFrame pairs a raw link-layer packet slice with its capture link type.
type capturedFrame struct {
	data     []byte
	linkType uint32
}

// Report summarizes verification of all UDP packets matching targetPort in a capture.
type Report struct {
	TotalFrames    int
	UDPMatched     int
	DecodedOK      int
	RoundTripExact int
	DecodeErrors   []string
	Mismatches     []string
	ByBlockType    map[termproto.BlockType]int
}

// DecodedFrame represents one TermProto UDP frame extracted from a .pcap/.pcapng capture.
type DecodedFrame struct {
	FrameIndex int                 `json:"frame"`
	Seq        uint16              `json:"seq"`
	BlockType  termproto.BlockType `json:"block_type"`
	AckStatus  uint16              `json:"ack_status,omitempty"`
	PayloadLen int                 `json:"payload_len"`
	Payload    string              `json:"payload,omitempty"`
	RawHex     string              `json:"raw_hex"`
	Error      string              `json:"error,omitempty"`
}

// readCaptureFile reads path bounded by maxCaptureFileBytes without a Stat/Read
// TOCTOU window (also safely bounding pipes/FIFOs and growing files).
func readCaptureFile(path string) ([]byte, error) {
	//nolint:gosec // G304: path is an operator-supplied PCAP/PCAPNG file path
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open capture %q: %w", path, err)
	}

	raw, readErr := io.ReadAll(io.LimitReader(f, maxCaptureFileBytes+1))
	closeErr := f.Close()
	if readErr != nil {
		return nil, fmt.Errorf("read capture %q: %w", path, readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close capture %q: %w", path, closeErr)
	}
	if int64(len(raw)) > maxCaptureFileBytes {
		return nil, fmt.Errorf("capture %q exceeds limit %d bytes", path, maxCaptureFileBytes)
	}
	return raw, nil
}

func buildDecodedFrame(frameIndex int, payload []byte, pkt termproto.Packet, decodeErr error) DecodedFrame {
	df := DecodedFrame{
		FrameIndex: frameIndex,
		PayloadLen: len(payload),
		RawHex:     hex.EncodeToString(payload),
	}
	if decodeErr != nil {
		df.Error = decodeErr.Error()
		return df
	}
	df.Seq = pkt.Seq
	df.BlockType = pkt.Type
	df.AckStatus = pkt.AckStatus
	if len(pkt.RawPayload) > 0 {
		df.Payload = pkt.PayloadString(charset.ISO88591)
	}
	return df
}

// DecodeFile extracts and decodes up to limit UDP TermProto frames (<= 0 = all) from path.
func DecodeFile(path string, targetPort uint16, limit int) ([]DecodedFrame, error) {
	raw, err := readCaptureFile(path)
	if err != nil {
		return nil, err
	}
	return DecodeBytes(raw, targetPort, limit)
}

// DecodeBytes extracts and decodes up to limit UDP TermProto frames (<= 0 = all) from raw capture bytes.
func DecodeBytes(raw []byte, targetPort uint16, limit int) ([]DecodedFrame, error) {
	frames, err := readCaptureFrames(raw)
	if err != nil {
		return nil, err
	}
	var (
		out   []DecodedFrame
		rxBuf [termproto.MaxPacketLen]byte
	)
	for i, frame := range frames {
		payload, ok := extractUDPPayloadWithLinkType(frame.data, frame.linkType, targetPort)
		if !ok {
			continue
		}
		pkt, derr := termproto.DecodeTo(rxBuf[:], payload)
		out = append(out, buildDecodedFrame(i+1, payload, pkt, derr))
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func readCaptureFrames(raw []byte) ([]capturedFrame, error) {
	if len(raw) < pcapGlobalHdrLen {
		return nil, errors.New("capture file too short")
	}
	magic := binary.LittleEndian.Uint32(raw[0:4])
	switch magic {
	case pcapMagicLE, pcapMagicLENano:
		return readPCAP(raw, binary.LittleEndian)
	case pcapMagicBE, pcapMagicBENano:
		return readPCAP(raw, binary.BigEndian)
	case pcapngSHBMagic:
		return readPCAPNG(raw)
	default:
		return nil, fmt.Errorf("unrecognized capture magic 0x%08x (want pcap or pcapng)", magic)
	}
}

// VerifyFile reads a .pcap or .pcapng file and validates every UDP packet whose
// source or destination port equals targetPort (e.g. 30464).
func VerifyFile(path string, targetPort uint16) (Report, error) {
	raw, err := readCaptureFile(path)
	if err != nil {
		return Report{}, err
	}
	return VerifyBytes(raw, targetPort)
}

// VerifyAndDecodeFile reads a .pcap or .pcapng file once, validating byte-for-byte
// TermProto round-tripping and returning all decoded frames in a single pass.
func VerifyAndDecodeFile(path string, targetPort uint16) (Report, []DecodedFrame, error) {
	raw, err := readCaptureFile(path)
	if err != nil {
		return Report{}, nil, err
	}
	return VerifyAndDecodeBytes(raw, targetPort)
}

// VerifyBytes validates raw .pcap or .pcapng bytes.
func VerifyBytes(raw []byte, targetPort uint16) (Report, error) {
	rep, _, err := verifyAndDecode(raw, targetPort, false)
	return rep, err
}

// VerifyAndDecodeBytes validates and decodes raw .pcap or .pcapng bytes in a single pass.
func VerifyAndDecodeBytes(raw []byte, targetPort uint16) (Report, []DecodedFrame, error) {
	return verifyAndDecode(raw, targetPort, true)
}

func verifyAndDecode(raw []byte, targetPort uint16, collectFrames bool) (Report, []DecodedFrame, error) {
	rep := Report{ByBlockType: make(map[termproto.BlockType]int)}
	frames, err := readCaptureFrames(raw)
	if err != nil {
		return rep, nil, err
	}

	var (
		decoded []DecodedFrame
		rxBuf   [termproto.MaxPacketLen]byte
		txBuf   [termproto.MaxPacketLen]byte
	)
	if collectFrames {
		decoded = make([]DecodedFrame, 0, len(frames))
	}
	rep.TotalFrames = len(frames)
	for i, frame := range frames {
		payload, ok := extractUDPPayloadWithLinkType(frame.data, frame.linkType, targetPort)
		if !ok {
			continue
		}
		rep.UDPMatched++
		pkt, derr := termproto.DecodeTo(rxBuf[:], payload)
		if collectFrames {
			decoded = append(decoded, buildDecodedFrame(i+1, payload, pkt, derr))
		}
		if derr != nil {
			rep.DecodeErrors = append(rep.DecodeErrors, fmt.Sprintf("frame %d: %v", i+1, derr))
			continue
		}
		rep.DecodedOK++
		rep.ByBlockType[pkt.Type]++

		reencoded, eerr := termproto.EncodeTo(txBuf[:], pkt)
		if eerr != nil {
			rep.Mismatches = append(rep.Mismatches, fmt.Sprintf("frame %d: re-encode failed: %v", i+1, eerr))
			continue
		}
		if bytes.Equal(payload, reencoded) {
			rep.RoundTripExact++
		} else {
			rep.Mismatches = append(rep.Mismatches, fmt.Sprintf("frame %d (type=%d seq=%d): byte mismatch (orig=%dB, reenc=%dB)", i+1, pkt.Type, pkt.Seq, len(payload), len(reencoded)))
		}
	}
	return rep, decoded, nil
}

func readPCAP(raw []byte, bo binary.ByteOrder) ([]capturedFrame, error) {
	linkType := bo.Uint32(raw[20:24])
	pos := uint64(pcapGlobalHdrLen)
	total := uint64(len(raw))
	var frames []capturedFrame
	for pos < total {
		if total-pos < pcapPacketHdrLen {
			return frames, io.ErrUnexpectedEOF
		}
		inclLen := uint64(bo.Uint32(raw[pos+8 : pos+12]))
		pos += pcapPacketHdrLen
		if inclLen > total-pos {
			return frames, io.ErrUnexpectedEOF
		}
		frames = append(frames, capturedFrame{data: raw[pos : pos+inclLen], linkType: linkType})
		pos += inclLen
	}
	return frames, nil
}

func parsePCAPNGSHBByteOrder(block []byte) (binary.ByteOrder, error) {
	if len(block) < pcapngSHBMinLen {
		return nil, io.ErrUnexpectedEOF
	}
	switch binary.LittleEndian.Uint32(block[8:12]) {
	case pcapngByteOrderLE:
		return binary.LittleEndian, nil
	case pcapngByteOrderBE:
		return binary.BigEndian, nil
	default:
		return nil, fmt.Errorf("invalid pcapng byte-order magic 0x%08x", binary.LittleEndian.Uint32(block[8:12]))
	}
}

func parsePCAPNGPacketBlock(block []byte, blockType uint32, bo binary.ByteOrder, ifaceTypes []uint32) (capturedFrame, bool, error) {
	blockLen := uint64(len(block))
	switch blockType {
	case pcapngEPBType:
		if blockLen < pcapngEPBMinLen {
			return capturedFrame{}, false, io.ErrUnexpectedEOF
		}
		ifaceID := bo.Uint32(block[8:12])
		capLen := uint64(bo.Uint32(block[20:24]))
		if capLen > blockLen-pcapngEPBMinLen {
			return capturedFrame{}, false, io.ErrUnexpectedEOF
		}
		lt := uint32(linkTypeEthernet)
		if int(ifaceID) < len(ifaceTypes) {
			lt = ifaceTypes[ifaceID]
		}
		return capturedFrame{data: block[pcapngEPBHdrLen : pcapngEPBHdrLen+capLen], linkType: lt}, true, nil
	case pcapngSPBType:
		if blockLen < pcapngSPBMinLen {
			return capturedFrame{}, false, io.ErrUnexpectedEOF
		}
		pktLen := min(uint64(bo.Uint32(block[8:12])), blockLen-pcapngSPBMinLen)
		lt := uint32(linkTypeEthernet)
		if len(ifaceTypes) > 0 {
			lt = ifaceTypes[0]
		}
		return capturedFrame{data: block[pcapngSPBHdrLen : pcapngSPBHdrLen+pktLen], linkType: lt}, true, nil
	default:
		return capturedFrame{}, false, nil
	}
}

func readPCAPNG(raw []byte) ([]capturedFrame, error) {
	var (
		bo         binary.ByteOrder = binary.LittleEndian
		ifaceTypes []uint32
		frames     []capturedFrame
		pos        uint64
		total      = uint64(len(raw))
	)
	for pos < total {
		if total-pos < pcapngMinBlockLen {
			return frames, io.ErrUnexpectedEOF
		}
		if binary.LittleEndian.Uint32(raw[pos:pos+4]) == pcapngSHBMagic {
			nextBO, err := parsePCAPNGSHBByteOrder(raw[pos:])
			if err != nil {
				return frames, err
			}
			bo = nextBO
			ifaceTypes = ifaceTypes[:0]
		}
		blockType := bo.Uint32(raw[pos : pos+4])
		blockLen := uint64(bo.Uint32(raw[pos+4 : pos+8]))
		if blockLen < pcapngMinBlockLen || blockLen%pcapngBlockAlign != 0 || blockLen > total-pos {
			return frames, io.ErrUnexpectedEOF
		}
		if trailerLen := uint64(bo.Uint32(raw[pos+blockLen-4 : pos+blockLen])); trailerLen != blockLen {
			return frames, fmt.Errorf("pcapng block trailer length mismatch: header=%d trailer=%d", blockLen, trailerLen)
		}

		block := raw[pos : pos+blockLen]
		if blockType == pcapngIDBType {
			if len(block) < pcapngIDBMinLen {
				return frames, io.ErrUnexpectedEOF
			}
			ifaceTypes = append(ifaceTypes, uint32(bo.Uint16(block[8:10])))
		} else if fr, ok, err := parsePCAPNGPacketBlock(block, blockType, bo, ifaceTypes); err != nil {
			return frames, err
		} else if ok {
			frames = append(frames, fr)
		}
		pos += blockLen
	}
	return frames, nil
}

// extractUDPPayload parses Ethernet -> IPv4/IPv6 -> UDP (plus 802.1Q/802.1ad VLANs or raw IP).
func extractUDPPayload(frame []byte, targetPort uint16) ([]byte, bool) {
	return extractUDPPayloadWithLinkType(frame, linkTypeEthernet, targetPort)
}

func extractUDPPayloadWithLinkType(frame []byte, linkType uint32, targetPort uint16) ([]byte, bool) {
	ip, etherType, ok := stripLinkHeader(frame, linkType)
	if !ok {
		return nil, false
	}
	switch etherType {
	case etherTypeIPv4:
		return extractIPv4UDP(ip, targetPort)
	case etherTypeIPv6:
		return extractIPv6UDP(ip, targetPort)
	default:
		return nil, false
	}
}

func stripLinkHeader(frame []byte, linkType uint32) ([]byte, uint16, bool) {
	switch linkType {
	case linkTypeLinuxSLL:
		if len(frame) < linuxSLLHdrLen {
			return nil, 0, false
		}
		return stripVLANTags(frame[linuxSLLHdrLen:], binary.BigEndian.Uint16(frame[14:16]))
	case linkTypeLinuxSLL2:
		if len(frame) < linuxSLL2HdrLen {
			return nil, 0, false
		}
		return stripVLANTags(frame[linuxSLL2HdrLen:], binary.BigEndian.Uint16(frame[0:2]))
	case linkTypeNull:
		if len(frame) < loopbackHdrLen {
			return nil, 0, false
		}
		return detectRawIP(frame[loopbackHdrLen:])
	case linkTypeRaw:
		return detectRawIP(frame)
	default:
		// Ethernet (with stacked VLAN support) and raw IPv4/IPv6 fallback.
		if len(frame) >= ethHdrLen {
			et := binary.BigEndian.Uint16(frame[12:14])
			if et == etherTypeIPv4 || et == etherTypeIPv6 || et == etherTypeVLAN8021Q || et == etherTypeVLAN8021AD {
				return stripVLANTags(frame[ethHdrLen:], et)
			}
		}
		return detectRawIP(frame)
	}
}

func stripVLANTags(payload []byte, etherType uint16) ([]byte, uint16, bool) {
	for range maxVLANTags {
		if etherType != etherTypeVLAN8021Q && etherType != etherTypeVLAN8021AD {
			break
		}
		if len(payload) < vlanTagLen {
			return nil, 0, false
		}
		etherType = binary.BigEndian.Uint16(payload[2:4])
		payload = payload[vlanTagLen:]
	}
	if etherType != etherTypeIPv4 && etherType != etherTypeIPv6 {
		return nil, 0, false
	}
	return payload, etherType, true
}

func detectRawIP(frame []byte) ([]byte, uint16, bool) {
	const (
		ipVersionShift = 4
		ipv4Version    = 4
		ipv6Version    = 6
	)
	if len(frame) == 0 {
		return nil, 0, false
	}
	switch frame[0] >> ipVersionShift {
	case ipv4Version:
		return frame, etherTypeIPv4, true
	case ipv6Version:
		return frame, etherTypeIPv6, true
	default:
		return nil, 0, false
	}
}

func extractIPv4UDP(ip []byte, targetPort uint16) ([]byte, bool) {
	const (
		ipv4VersionShift = 4
		ipv4Version      = 4
		ipv4IHLMask      = 0x0F
		ipv4WordBytes    = 4
	)
	if len(ip) < ipv4MinHdrLen || (ip[0]>>ipv4VersionShift) != ipv4Version || ip[9] != ipProtoUDP {
		return nil, false
	}
	// Skip non-initial IPv4 fragments: they carry no UDP header at ip[ihl:].
	if binary.BigEndian.Uint16(ip[6:8])&ipv4FragOffsetMask != 0 {
		return nil, false
	}
	ihl := int(ip[0]&ipv4IHLMask) * ipv4WordBytes
	totalLen := int(binary.BigEndian.Uint16(ip[2:4]))
	if ihl < ipv4MinHdrLen || totalLen < ihl+udpHdrLen || totalLen > len(ip) {
		return nil, false
	}
	return matchUDPPayload(ip[ihl:totalLen], targetPort)
}

func extractIPv6UDP(ip []byte, targetPort uint16) ([]byte, bool) {
	const (
		ipv6VersionShift = 4
		ipv6Version      = 6
	)
	if len(ip) < ipv6HdrLen || (ip[0]>>ipv6VersionShift) != ipv6Version || ip[6] != ipProtoUDP {
		return nil, false
	}
	payloadLen := int(binary.BigEndian.Uint16(ip[4:6]))
	if payloadLen < udpHdrLen || ipv6HdrLen+payloadLen > len(ip) {
		return nil, false
	}
	return matchUDPPayload(ip[ipv6HdrLen:ipv6HdrLen+payloadLen], targetPort)
}

func matchUDPPayload(udp []byte, targetPort uint16) ([]byte, bool) {
	if len(udp) < udpHdrLen {
		return nil, false
	}
	srcPort := binary.BigEndian.Uint16(udp[0:2])
	dstPort := binary.BigEndian.Uint16(udp[2:4])
	if srcPort != targetPort && dstPort != targetPort {
		return nil, false
	}
	udpLen := int(binary.BigEndian.Uint16(udp[4:6]))
	if udpLen < udpHdrLen || udpLen > len(udp) {
		return nil, false
	}
	return udp[udpHdrLen:udpLen], true
}
