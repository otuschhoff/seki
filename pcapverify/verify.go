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

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/charset"
)

const (
	pcapMagicLE         = 0xa1b2c3d4
	pcapMagicLENano     = 0xa1b23c4d
	pcapMagicBE         = 0xd4c3b2a1
	pcapMagicBENano     = 0x4d3cb2a1
	pcapngSHBMagic      = 0x0a0d0d0a
	pcapngEPBType       = 0x00000006
	pcapGlobalHdrLen    = 24
	pcapPacketHdrLen    = 16
	pcapngMinBlockLen   = 12
	pcapngEPBHdrLen     = 28 // 8B block hdr + 4B iface + 8B ts + 4B caplen + 4B origlen
	pcapngEPBMinLen     = pcapngEPBHdrLen + 4
	ethHdrLen           = 14
	ethVLANHdrLen       = 18
	ipv4MinHdrLen       = 20
	udpHdrLen           = 8
	etherTypeIPv4       = 0x0800
	etherTypeVLAN8021Q  = 0x8100
	ipProtoUDP          = 17
	maxCaptureFileBytes = 512 << 20 // 512 MiB safety cap to prevent OOM on huge captures
)

// Report summarizes verification of all UDP packets matching targetPort in a capture.
type Report struct {
	TotalFrames    int
	UDPMatched     int
	DecodedOK      int
	RoundTripExact int
	DecodeErrors   []string
	Mismatches     []string
	ByBlockType    map[TermProto.BlockType]int
}

// DecodedFrame represents one TermProto UDP frame extracted from a .pcap/.pcapng capture.
type DecodedFrame struct {
	FrameIndex int               `json:"frame"`
	Seq        uint16            `json:"seq"`
	BlockType  TermProto.BlockType `json:"block_type"`
	AckStatus  uint16            `json:"ack_status,omitempty"`
	PayloadLen int               `json:"payload_len"`
	Payload    string            `json:"payload,omitempty"`
	RawHex     string            `json:"raw_hex"`
	Error      string            `json:"error,omitempty"`
}

func readCaptureFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat capture %q: %w", path, err)
	}
	if info.Size() > maxCaptureFileBytes {
		return nil, fmt.Errorf("capture %q size %d bytes exceeds limit %d bytes", path, info.Size(), maxCaptureFileBytes)
	}
	//nolint:gosec // G304: path is an operator-supplied PCAP/PCAPNG file path
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read capture %q: %w", path, err)
	}
	return raw, nil
}

// DecodeFile extracts and decodes up to limit UDP TermProto frames (0 = all) from path.
func DecodeFile(path string, targetPort uint16, limit int) ([]DecodedFrame, error) {
	raw, err := readCaptureFile(path)
	if err != nil {
		return nil, err
	}
	return DecodeBytes(raw, targetPort, limit)
}

// DecodeBytes extracts and decodes up to limit UDP TermProto frames (0 = all) from raw capture bytes.
func DecodeBytes(raw []byte, targetPort uint16, limit int) ([]DecodedFrame, error) {
	frames, err := readCaptureFrames(raw)
	if err != nil {
		return nil, err
	}
	var out []DecodedFrame
	for i, frame := range frames {
		payload, ok := extractUDPPayload(frame, targetPort)
		if !ok {
			continue
		}
		df := DecodedFrame{
			FrameIndex: i + 1,
			PayloadLen: len(payload),
			RawHex:     hex.EncodeToString(payload),
		}
		pkt, err := TermProto.Decode(payload)
		if err != nil {
			df.Error = err.Error()
		} else {
			df.Seq = pkt.Seq
			df.BlockType = pkt.Type
			df.AckStatus = pkt.AckStatus
			if len(pkt.RawPayload) > 0 {
				df.Payload = pkt.PayloadString(charset.ISO88591)
			}
		}
		out = append(out, df)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func readCaptureFrames(raw []byte) ([][]byte, error) {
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
	rep := Report{ByBlockType: make(map[TermProto.BlockType]int)}
	frames, err := readCaptureFrames(raw)
	if err != nil {
		return rep, nil, err
	}

	var decoded []DecodedFrame
	if collectFrames {
		decoded = make([]DecodedFrame, 0, len(frames))
	}
	rep.TotalFrames = len(frames)
	for i, frame := range frames {
		payload, ok := extractUDPPayload(frame, targetPort)
		if !ok {
			continue
		}
		rep.UDPMatched++
		pkt, err := TermProto.Decode(payload)
		if err != nil {
			rep.DecodeErrors = append(rep.DecodeErrors, fmt.Sprintf("frame %d: %v", i+1, err))
			if collectFrames {
				decoded = append(decoded, DecodedFrame{
					FrameIndex: i + 1,
					PayloadLen: len(payload),
					RawHex:     hex.EncodeToString(payload),
					Error:      err.Error(),
				})
			}
			continue
		}
		rep.DecodedOK++
		rep.ByBlockType[pkt.Type]++

		if collectFrames {
			df := DecodedFrame{
				FrameIndex: i + 1,
				Seq:        pkt.Seq,
				BlockType:  pkt.Type,
				AckStatus:  pkt.AckStatus,
				PayloadLen: len(payload),
				RawHex:     hex.EncodeToString(payload),
			}
			if len(pkt.RawPayload) > 0 {
				df.Payload = pkt.PayloadString(charset.ISO88591)
			}
			decoded = append(decoded, df)
		}

		reencoded, err := TermProto.Encode(pkt)
		if err != nil {
			rep.Mismatches = append(rep.Mismatches, fmt.Sprintf("frame %d: re-encode failed: %v", i+1, err))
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

func readPCAP(raw []byte, bo binary.ByteOrder) ([][]byte, error) {
	pos := uint64(pcapGlobalHdrLen)
	total := uint64(len(raw))
	var frames [][]byte
	for pos+pcapPacketHdrLen <= total {
		inclLen := uint64(bo.Uint32(raw[pos+8 : pos+12]))
		pos += pcapPacketHdrLen
		if inclLen > total-pos {
			return frames, io.ErrUnexpectedEOF
		}
		frames = append(frames, raw[pos:pos+inclLen])
		pos += inclLen
	}
	return frames, nil
}

func readPCAPNG(raw []byte) ([][]byte, error) {
	pos := uint64(0)
	total := uint64(len(raw))
	var frames [][]byte
	for pos+pcapngMinBlockLen <= total {
		blockType := binary.LittleEndian.Uint32(raw[pos : pos+4])
		blockLen := uint64(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		if blockLen < pcapngMinBlockLen || blockLen > total-pos {
			return frames, io.ErrUnexpectedEOF
		}
		if blockType == pcapngEPBType && blockLen >= pcapngEPBMinLen {
			capLen := uint64(binary.LittleEndian.Uint32(raw[pos+20 : pos+24]))
			if capLen <= blockLen-pcapngEPBMinLen {
				frames = append(frames, raw[pos+pcapngEPBHdrLen:pos+pcapngEPBHdrLen+capLen])
			}
		}
		pos += blockLen
	}
	return frames, nil
}

// extractUDPPayload parses Ethernet -> IPv4 -> UDP (and handles 802.1Q VLAN tags or raw IPv4).
func extractUDPPayload(frame []byte, targetPort uint16) ([]byte, bool) {
	const (
		ipv4VersionShift = 4
		ipv4Version      = 4
		ipv4IHLMask      = 0x0F
		ipv4WordBytes    = 4
	)
	var ip []byte
	switch {
	case len(frame) >= ethHdrLen && binary.BigEndian.Uint16(frame[12:14]) == etherTypeIPv4:
		ip = frame[ethHdrLen:]
	case len(frame) >= ethVLANHdrLen && binary.BigEndian.Uint16(frame[12:14]) == etherTypeVLAN8021Q && binary.BigEndian.Uint16(frame[16:18]) == etherTypeIPv4:
		ip = frame[ethVLANHdrLen:]
	case len(frame) >= ipv4MinHdrLen && (frame[0]>>ipv4VersionShift) == ipv4Version:
		ip = frame
	default:
		return nil, false
	}
	if len(ip) < ipv4MinHdrLen || (ip[0]>>ipv4VersionShift) != ipv4Version || ip[9] != ipProtoUDP {
		return nil, false
	}
	ihl := int(ip[0]&ipv4IHLMask) * ipv4WordBytes
	if ihl < ipv4MinHdrLen || len(ip) < ihl+udpHdrLen {
		return nil, false
	}
	udp := ip[ihl:]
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
