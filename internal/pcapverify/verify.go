// Package pcapverify parses classic .pcap and .pcapng captures (pure Go, no
// libpcap/cgo) and verifies byte-for-byte TermProto UDP DataBlock round-tripping.
package pcapverify

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/otuschhoff/seki/internal/TermProto"
)

const (
	pcapMagicLE       = 0xa1b2c3d4
	pcapMagicLENano   = 0xa1b23c4d
	pcapMagicBE       = 0xd4c3b2a1
	pcapMagicBENano   = 0x4d3cb2a1
	pcapngSHBMagic    = 0x0a0d0d0a
	pcapngEPBType     = 0x00000006
	pcapGlobalHdrLen  = 24
	pcapPacketHdrLen  = 16
	etherTypeIPv4     = 0x0800
	etherTypeVLAN8021 = 0x8100
	ipProtoUDP        = 17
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

// VerifyFile reads a .pcap or .pcapng file and validates every UDP packet whose
// source or destination port equals targetPort (e.g. 30464).
func VerifyFile(path string, targetPort uint16) (Report, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Report{}, fmt.Errorf("read capture %q: %w", path, err)
	}
	return VerifyBytes(raw, targetPort)
}

// VerifyBytes validates raw .pcap or .pcapng bytes.
func VerifyBytes(raw []byte, targetPort uint16) (Report, error) {
	rep := Report{ByBlockType: make(map[TermProto.BlockType]int)}
	if len(raw) < pcapGlobalHdrLen {
		return rep, errors.New("capture file too short")
	}
	magic := binary.LittleEndian.Uint32(raw[0:4])
	var frames [][]byte
	var err error
	switch magic {
	case pcapMagicLE, pcapMagicLENano:
		frames, err = readPCAP(raw, binary.LittleEndian)
	case pcapMagicBE, pcapMagicBENano:
		frames, err = readPCAP(raw, binary.BigEndian)
	case pcapngSHBMagic:
		frames, err = readPCAPNG(raw)
	default:
		return rep, fmt.Errorf("unrecognized capture magic 0x%08x (want pcap or pcapng)", magic)
	}
	if err != nil {
		return rep, err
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
			continue
		}
		rep.DecodedOK++
		rep.ByBlockType[pkt.Type]++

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
	return rep, nil
}

func readPCAP(raw []byte, bo binary.ByteOrder) ([][]byte, error) {
	pos := pcapGlobalHdrLen
	var frames [][]byte
	for pos+pcapPacketHdrLen <= len(raw) {
		inclLen := int(bo.Uint32(raw[pos+8 : pos+12]))
		pos += pcapPacketHdrLen
		if inclLen < 0 || pos+inclLen > len(raw) {
			return frames, io.ErrUnexpectedEOF
		}
		frames = append(frames, raw[pos:pos+inclLen])
		pos += inclLen
	}
	return frames, nil
}

func readPCAPNG(raw []byte) ([][]byte, error) {
	pos := 0
	var frames [][]byte
	for pos+12 <= len(raw) {
		blockType := binary.LittleEndian.Uint32(raw[pos : pos+4])
		blockLen := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		if blockLen < 12 || pos+blockLen > len(raw) {
			return frames, io.ErrUnexpectedEOF
		}
		// Enhanced Packet Block: 8B hdr + 4B iface + 8B ts + 4B caplen + 4B origlen = 28B
		if blockType == pcapngEPBType && blockLen >= 32 {
			capLen := int(binary.LittleEndian.Uint32(raw[pos+20 : pos+24]))
			if 28+capLen <= blockLen-4 {
				frames = append(frames, raw[pos+28:pos+28+capLen])
			}
		}
		pos += blockLen
	}
	return frames, nil
}

// extractUDPPayload parses Ethernet -> IPv4 -> UDP (and handles 802.1Q VLAN tags or raw IPv4).
func extractUDPPayload(frame []byte, targetPort uint16) ([]byte, bool) {
	var ip []byte
	if len(frame) >= 14 && (binary.BigEndian.Uint16(frame[12:14]) == etherTypeIPv4) {
		ip = frame[14:]
	} else if len(frame) >= 18 && binary.BigEndian.Uint16(frame[12:14]) == etherTypeVLAN8021 && binary.BigEndian.Uint16(frame[16:18]) == etherTypeIPv4 {
		ip = frame[18:]
	} else if len(frame) >= 20 && (frame[0]>>4) == 4 {
		ip = frame
	} else {
		return nil, false
	}
	if len(ip) < 20 || (ip[0]>>4) != 4 || ip[9] != ipProtoUDP {
		return nil, false
	}
	ihl := int(ip[0]&0x0F) * 4
	if ihl < 20 || len(ip) < ihl+8 {
		return nil, false
	}
	udp := ip[ihl:]
	srcPort := binary.BigEndian.Uint16(udp[0:2])
	dstPort := binary.BigEndian.Uint16(udp[2:4])
	if srcPort != targetPort && dstPort != targetPort {
		return nil, false
	}
	udpLen := int(binary.BigEndian.Uint16(udp[4:6]))
	if udpLen < 8 || udpLen > len(udp) {
		return nil, false
	}
	return udp[8:udpLen], true
}
