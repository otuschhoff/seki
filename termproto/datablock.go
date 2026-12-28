// Package termproto implements the TermProto-compatible UDP DataBlock wire
// protocol (port 30464) and per-terminal actor state machine.
//
// Wire framing summary (all multi-byte integers are big-endian):
//   - Bytes [0..1]: Sequence number (uint16, wraps 65535 -> 1; 0 for ConfigRequest/ConfigData)
//   - Bytes [2..3]: BlockType (uint16):
//     0x0000 LivePulse (4B, S->T), 0x0001 ConfigRequest (4B/6B, T->S),
//     0x0002 ConfigData (56B, S->T), 0x0003 Reset (4B, S->T),
//     0x0008 Status (68B, T->S) / DataEight (>68B + NUL, T->S),
//     0x0009 DataEightAck (4B, S->T), 0x0011 DataEleven (10B hdr + payload + NUL, S->T),
//     0x0012 DataTwelve (6B hdr + payload + NUL, S->T), 0x0013 DataAck (>=6B, T->S).
package termproto

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
)

// BlockType identifies a TermProto UDP DataBlock packet type (bytes 2..3 big-endian).
type BlockType uint16

const (
	// BlockLivePulse is the 4-byte server-to-terminal keepalive reply.
	BlockLivePulse BlockType = 0x0000
	// BlockConfigRequest is the 4- or 6-byte terminal-to-server configuration request.
	BlockConfigRequest BlockType = 0x0001
	// BlockConfigData is the 56-byte server-to-terminal configuration response.
	BlockConfigData BlockType = 0x0002
	// BlockReset is the 4-byte server-to-terminal reset command.
	BlockReset BlockType = 0x0003
	// BlockDataEight is the terminal-to-server heartbeat (68B) or booking/status record (>68B).
	BlockDataEight BlockType = 0x0008
	// BlockDataEightAck is the 4-byte server-to-terminal acknowledgement for BlockDataEight.
	BlockDataEightAck BlockType = 0x0009
	// BlockDataEleven is the server-to-terminal command/record frame (10B header + payload + NUL).
	BlockDataEleven BlockType = 0x0011
	// BlockDataTwelve is the short server-to-terminal command/record frame (6B header + payload + NUL).
	BlockDataTwelve BlockType = 0x0012
	// BlockDataAck is the terminal-to-server acknowledgement for BlockDataEleven/BlockDataTwelve.
	BlockDataAck BlockType = 0x0013

	// BlockEncConfigRequest is an encrypted ConfigRequest frame (0x0F00 | BlockConfigRequest).
	BlockEncConfigRequest BlockType = 0x0F01
	// BlockEncDataEight is an encrypted DataEight frame (0x0F00 | BlockDataEight).
	BlockEncDataEight BlockType = 0x0F08
	// BlockEncDataAck is an encrypted DataAck frame (0x0F00 | BlockDataAck).
	BlockEncDataAck BlockType = 0x0F13
)

const (
	// AddrLen is the fixed byte length of a 2-character TermProto terminal address (e.g. "@@", "A@", "CA").
	AddrLen = 2
	// HeaderLen is the fixed byte length of the common TermProto DataBlock header (Seq + BlockType).
	HeaderLen = 4
	// ConfigRequestVerLen is the byte length of a versioned ConfigRequest frame.
	ConfigRequestVerLen = 6
	// ConfigDataLen is the fixed byte length of a ConfigData response frame.
	ConfigDataLen = 56
	// StatusLen is the fixed byte length of a payload-less DataEight heartbeat frame.
	StatusLen = 68
	// DataElevenHdr is the header length of a DataEleven command frame before payload bytes.
	DataElevenHdr = 10
	// DataTwelveHdr is the header length of a short DataTwelve command frame before payload bytes.
	DataTwelveHdr = 6
	// DataAckHdr is the minimum byte length of a DataAck frame (Seq + Type + AckStatus).
	DataAckHdr = 6
	// MaxPacketLen is the maximum TermProto UDP datagram size in bytes.
	MaxPacketLen = 512
	// MaxDataEightPayload is the maximum DataEight payload length (443 B) leaving
	// room for the 68 B status header and 1 B mandatory trailing NUL within 512 B.
	MaxDataEightPayload = MaxPacketLen - StatusLen - 1
	// MaxDataElevenPayload is the maximum DataEleven payload length (501 B) leaving
	// room for the 10 B header and 1 B mandatory trailing NUL within 512 B.
	// Payloads of 502 B or more are rejected with ErrPayloadTooLarge rather than
	// emitting an unterminated 512 B frame.
	MaxDataElevenPayload = MaxPacketLen - DataElevenHdr - 1
	// MaxDataTwelvePayload is the maximum DataTwelve payload length (505 B) leaving
	// room for the 6 B header and 1 B mandatory trailing NUL within 512 B.
	MaxDataTwelvePayload = MaxPacketLen - DataTwelveHdr - 1
	// MaxDataAckDialogLen is the maximum DataAck DialogAnswer length (506 B)
	// within the 512 B UDP datagram limit.
	MaxDataAckDialogLen = MaxPacketLen - DataAckHdr

	// OnlineModeCommand switches a terminal into Online operating mode (" T0").
	OnlineModeCommand = " T0"
	// OfflineModeCommand switches a terminal into Offline operating mode (" T1").
	OfflineModeCommand = " T1"
	// AutonomousModeCommand switches a terminal into Autonomous operating mode (" T2").
	AutonomousModeCommand = " T2"

	// TimeRequestSuffix is the terminal-to-server DataEight clock-loss suffix ("<addr>0U8").
	TimeRequestSuffix = "U8"
	// DateTimeWritePrefix is the server-to-terminal DataEleven clock-write command prefix ("<addr> U1YYMMDDHHMMSS").
	DateTimeWritePrefix = " U1"
	// DateTimeWriteLayout is the Go time layout ("YYMMDDHHMMSS") used by U1 clock writes.
	DateTimeWriteLayout = "060102150405"
	// ProgramNumberReadCmd requests the terminal firmware program number ("<addr>0SV1...").
	ProgramNumberReadCmd = " T8"
	// DSTReadCmd reads the current DST schedule from legacy [660] controllers ("<addr>0>3E01...").
	DSTReadCmd = " >8E01"
	// ParameterCommitCmd commits staged >3p / >3lk / >3L parameter downloads.
	ParameterCommitCmd = " >9"
	// MasterCommitCmd commits staged Y0 / Y1 badge master records.
	MasterCommitCmd = " Y9"
	// BufferResetCmd resets the terminal parameter buffer before TransparentDataDownload.
	BufferResetCmd = " -00"

	// maxSeqNum is the highest 16-bit TermProto sequence number before wrapping to 1.
	maxSeqNum uint16 = 0xFFFF

	// ConfigData wire baud-rate encoding bounds: values 0..7 are wire enum codes
	// (0=38400, 1=19200, 2=9600, 3=4800, 4=2400, 5=1200, 6=600, 7=300 bps).
	configBPSMaxWireCode = 7
	configBPSBaseRate    = 300

	// AckStatusOK is the standard hardware acceptance code in BlockDataAck (0x0003).
	AckStatusOK uint16 = 0x0003
	// AckStatusNACK is the standard hardware rejection code in BlockDataAck (0x0004).
	AckStatusNACK uint16 = 0x0004
	// AckStatusLegacy0 is the legacy zero acceptance code seen in older firmware.
	AckStatusLegacy0 uint16 = 0x0000
)

// IsAckOK reports whether a BlockDataAck status code represents terminal acceptance.
func IsAckOK(status uint16) bool {
	return status == AckStatusOK || status == AckStatusLegacy0
}

var (
	// ErrPacketTooShort is returned when a UDP datagram is shorter than HeaderLen.
	ErrPacketTooShort = errors.New("termproto: packet shorter than 4-byte header")
	// ErrInvalidLength is returned when a packet's length violates its BlockType framing.
	ErrInvalidLength = errors.New("termproto: invalid packet length for block type")
	// ErrUnsupportedType is returned when an unknown or encrypted BlockType cannot be decoded/encoded.
	ErrUnsupportedType = errors.New("termproto: unsupported block type")
	// ErrPayloadTooLarge is returned when an encoded packet would exceed MaxPacketLen.
	ErrPayloadTooLarge = errors.New("termproto: payload exceeds 512-byte UDP block limit")
	// ErrInvalidAddress is returned when GID or DID falls outside TermProto's 0..63 range.
	ErrInvalidAddress = errors.New("termproto: GID/DID out of range 0..63")
)

// FormatAddress encodes numeric GID/DID (0..63) into a 2-byte TermProto ASCII address.
func FormatAddress(gid, did int) (string, error) {
	if gid < 0 || gid > config.MaxTermProtoID || did < 0 || did > config.MaxTermProtoID {
		return "", fmt.Errorf("%w: gid=%d did=%d", ErrInvalidAddress, gid, did)
	}
	return string([]byte{byte(config.TermProtoAddrBase + gid), byte(config.TermProtoAddrBase + did)}), nil
}

func parseAddressBytes(b0, b1 byte) (int, int, bool) {
	if b0 < config.TermProtoAddrBase || b0 > config.TermProtoAddrBase+config.MaxTermProtoID ||
		b1 < config.TermProtoAddrBase || b1 > config.TermProtoAddrBase+config.MaxTermProtoID {
		return 0, 0, false
	}
	return int(b0 - config.TermProtoAddrBase), int(b1 - config.TermProtoAddrBase), true
}

// ParseAddress decodes a 2-byte TermProto ASCII address (or address prefix) into
// numeric GID and DID in [0..63].
func ParseAddress(addr string) (int, int, bool) {
	if len(addr) < AddrLen {
		return 0, 0, false
	}
	return parseAddressBytes(addr[0], addr[1])
}

// NextSeq increments a TermProto 16-bit sequence number, wrapping 65535 -> 1
// per the TermProto DataBlock wire specification (sequence 0 is reserved for
// ConfigRequest/ConfigData).
func NextSeq(seq uint16) uint16 {
	if seq == maxSeqNum {
		return 1
	}
	return seq + 1
}

// EncodeConfigBPS converts a human-readable serial baud rate (300..38400 bps)
// into the TermProto ConfigData wire enum code (0=38400, 1=19200, 2=9600, 3=4800,
// 4=2400, 5=1200, 6=600, 7=300). Values already in 0..7 are returned unchanged
// so callers may pass either a wire code or an explicit baud rate.
func EncodeConfigBPS(bps uint32) uint32 {
	if bps <= configBPSMaxWireCode {
		return bps
	}
	v := bps / configBPSBaseRate
	for code := uint32(configBPSMaxWireCode); code > 0; code-- {
		v >>= 1
		if v == 0 {
			return code
		}
	}
	return 0
}

// DecodeConfigBPS converts a TermProto ConfigData wire baud enum code (0..7)
// back to bits-per-second (38400 down to 300). Values > 7 are returned unchanged.
func DecodeConfigBPS(code uint32) uint32 {
	if code > configBPSMaxWireCode {
		return code
	}
	return configBPSBaseRate << (configBPSMaxWireCode - code)
}

// EncodeConfigMode ensures the mandatory base bits (0x03) are set in the
// ConfigData serial mode bitmask (e.g. upgrading legacy 120 -> 123 / 0x7B for 7E1).
func EncodeConfigMode(mode uint32) uint32 {
	if mode == 0 {
		return config.Mode7E1
	}
	if mode&config.ModeBase == 0 {
		return mode | config.ModeBase
	}
	return mode
}

// Packet is a decoded TermProto UDP DataBlock.
type Packet struct {
	Seq  uint16
	Type BlockType

	// ConfigRequest fields (BlockConfigRequest)
	ConfigVersion uint16

	// ConfigData fields (BlockConfigData, 56 bytes)
	Config *ConfigData

	// Status / DataEight fields (BlockDataEight)
	StatusHeader [64]byte // bytes 4..67
	HasPayload   bool     // true when len(raw) > 68 (DataEight booking/record)
	RawPayload   []byte   // bytes 68..len-2 (excluding trailing NUL)

	// DataEleven / DataTwelve fields (BlockDataEleven, BlockDataTwelve)
	LastRecvSeq uint16 // bytes 4..5 in DataEleven
	DeviceID    uint16 // bytes 8..9 in DataEleven, bytes 4..5 in DataTwelve

	// DataAck fields (BlockDataAck)
	AckStatus    uint16 // bytes 4..5
	DialogAnswer []byte // bytes 6..len
}

// ConfigData holds the 52-byte payload of a BlockConfigData (total 56 bytes).
type ConfigData struct {
	ServerIP         [4]byte
	GroupID          uint32
	DeviceRangeStart uint32
	DeviceRangeEnd   uint32
	BPS              uint32
	Mode             uint32
	InterfaceType    uint32
	Flags            uint32
	PollTimeout      uint32
	Reserve1         uint32
	Reserve2         uint32
	Reserve3         uint32
	Reserve4         uint32
}

// PayloadString decodes RawPayload using the given terminal character encoding.
func (p Packet) PayloadString(enc charset.Encoding) string {
	return charset.Decode(p.RawPayload, enc)
}

// GroupAndDeviceID extracts the TermProto GID and DID from the first two bytes of
// RawPayload (bytes - 64) without allocating, returning ok=false if RawPayload is invalid.
func (p Packet) GroupAndDeviceID() (int, int, bool) {
	if len(p.RawPayload) < AddrLen {
		return 0, 0, false
	}
	return parseAddressBytes(p.RawPayload[0], p.RawPayload[1])
}

func decodeConfigRequestVersion(raw []byte) (uint16, error) {
	if len(raw) == HeaderLen {
		return 0, nil
	}
	if len(raw) < ConfigRequestVerLen {
		return 0, fmt.Errorf("%w: ConfigRequest expected %d or >= %d bytes, got %d", ErrInvalidLength, HeaderLen, ConfigRequestVerLen, len(raw))
	}
	return binary.BigEndian.Uint16(raw[4:ConfigRequestVerLen]), nil
}

func decodeConfigDataPayload(raw []byte) (*ConfigData, error) {
	if len(raw) < ConfigDataLen {
		return nil, fmt.Errorf("%w: ConfigData expected %d bytes, got %d", ErrInvalidLength, ConfigDataLen, len(raw))
	}
	cd := &ConfigData{
		GroupID:          binary.BigEndian.Uint32(raw[8:12]),
		DeviceRangeStart: binary.BigEndian.Uint32(raw[12:16]),
		DeviceRangeEnd:   binary.BigEndian.Uint32(raw[16:20]),
		BPS:              binary.BigEndian.Uint32(raw[20:24]),
		Mode:             binary.BigEndian.Uint32(raw[24:28]),
		InterfaceType:    binary.BigEndian.Uint32(raw[28:32]),
		Flags:            binary.BigEndian.Uint32(raw[32:36]),
		PollTimeout:      binary.BigEndian.Uint32(raw[36:40]),
		Reserve1:         binary.BigEndian.Uint32(raw[40:44]),
		Reserve2:         binary.BigEndian.Uint32(raw[44:48]),
		Reserve3:         binary.BigEndian.Uint32(raw[48:52]),
		Reserve4:         binary.BigEndian.Uint32(raw[52:56]),
	}
	copy(cd.ServerIP[:], raw[4:8])
	return cd, nil
}

// Decode parses a TermProto UDP wire datagram into a Packet, allocating a fresh
// payload slice when present.
func Decode(raw []byte) (Packet, error) {
	return DecodeTo(nil, raw)
}

// DecodeTo parses a TermProto UDP wire datagram into a Packet, copying any
// payload or dialog-answer bytes into dst when cap(dst) is sufficient.
// Datagrams exceeding [MaxPacketLen] (512 B) are rejected fail-closed so the
// engine's pooled RX buffers never overflow or accept oversized bookings.
func DecodeTo(dst []byte, raw []byte) (Packet, error) {
	if len(raw) < HeaderLen {
		return Packet{}, fmt.Errorf("%w: got %d bytes", ErrPacketTooShort, len(raw))
	}
	if len(raw) > MaxPacketLen {
		return Packet{}, fmt.Errorf("%w: packet %d bytes exceeds max %d", ErrInvalidLength, len(raw), MaxPacketLen)
	}
	pkt := Packet{
		Seq:  binary.BigEndian.Uint16(raw[0:2]),
		Type: BlockType(binary.BigEndian.Uint16(raw[2:4])),
	}

	switch pkt.Type {
	case BlockLivePulse, BlockReset, BlockDataEightAck:
		if len(raw) != HeaderLen {
			return Packet{}, fmt.Errorf("%w: block %d expected 4 bytes, got %d", ErrInvalidLength, pkt.Type, len(raw))
		}
		return pkt, nil

	case BlockConfigRequest, BlockEncConfigRequest:
		ver, err := decodeConfigRequestVersion(raw)
		if err != nil {
			return Packet{}, err
		}
		pkt.ConfigVersion = ver
		return pkt, nil

	case BlockConfigData:
		cd, err := decodeConfigDataPayload(raw)
		if err != nil {
			return Packet{}, err
		}
		pkt.Config = cd
		return pkt, nil

	case BlockDataEight:
		if len(raw) < StatusLen {
			return Packet{}, fmt.Errorf("%w: DataEight/Status expected >= %d bytes, got %d", ErrInvalidLength, StatusLen, len(raw))
		}
		copy(pkt.StatusHeader[:], raw[4:StatusLen])
		if len(raw) > StatusLen {
			pkt.HasPayload = true
			pkt.RawPayload = copyTrimNULTo(dst, raw[StatusLen:])
		}
		return pkt, nil

	case BlockDataEleven:
		if len(raw) < DataElevenHdr+1 {
			return Packet{}, fmt.Errorf("%w: DataEleven expected >= %d bytes, got %d", ErrInvalidLength, DataElevenHdr+1, len(raw))
		}
		pkt.LastRecvSeq = binary.BigEndian.Uint16(raw[4:6])
		pkt.DeviceID = binary.BigEndian.Uint16(raw[8:10])
		pkt.HasPayload = true
		pkt.RawPayload = copyTrimNULTo(dst, raw[DataElevenHdr:])
		return pkt, nil

	case BlockDataTwelve:
		if len(raw) < DataTwelveHdr+1 {
			return Packet{}, fmt.Errorf("%w: DataTwelve expected >= %d bytes, got %d", ErrInvalidLength, DataTwelveHdr+1, len(raw))
		}
		pkt.DeviceID = binary.BigEndian.Uint16(raw[4:6])
		pkt.HasPayload = true
		pkt.RawPayload = copyTrimNULTo(dst, raw[DataTwelveHdr:])
		return pkt, nil

	case BlockDataAck:
		return decodeDataAck(dst, raw, pkt)

	case BlockEncDataEight, BlockEncDataAck:
		return pkt, fmt.Errorf("%w: encrypted block 0x%04x", ErrUnsupportedType, uint16(pkt.Type))

	default:
		return pkt, fmt.Errorf("%w: 0x%04x", ErrUnsupportedType, uint16(pkt.Type))
	}
}

func decodeDataAck(dst, raw []byte, pkt Packet) (Packet, error) {
	if len(raw) < DataAckHdr {
		return Packet{}, fmt.Errorf("%w: DataAck expected >= %d bytes, got %d", ErrInvalidLength, DataAckHdr, len(raw))
	}
	pkt.AckStatus = binary.BigEndian.Uint16(raw[4:DataAckHdr])
	if len(raw) > DataAckHdr {
		pkt.DialogAnswer = copyBytesTo(dst, raw[DataAckHdr:])
	}
	return pkt, nil
}

func copyBytesTo(dst, src []byte) []byte {
	if dst != nil && cap(dst) >= len(src) {
		out := dst[:len(src)]
		copy(out, src)
		return out
	}
	return append([]byte(nil), src...)
}

func copyTrimNULTo(dst, b []byte) []byte {
	if len(b) > 0 && b[len(b)-1] == 0x00 {
		b = b[:len(b)-1]
	}
	return copyBytesTo(dst, b)
}

// Encode serializes a Packet into a freshly allocated TermProto UDP wire slice.
func Encode(pkt Packet) ([]byte, error) {
	return EncodeTo(nil, pkt)
}

// EncodeTo serializes a Packet into dst (allocating if cap(dst) is insufficient)
// and returns the subslice containing the exact TermProto UDP wire bytes.
func EncodeTo(dst []byte, pkt Packet) ([]byte, error) {
	alloc := func(n int) []byte {
		if cap(dst) >= n {
			b := dst[:n]
			clear(b)
			return b
		}
		return make([]byte, n)
	}

	switch pkt.Type {
	case BlockLivePulse, BlockReset, BlockDataEightAck:
		buf := alloc(HeaderLen)
		binary.BigEndian.PutUint16(buf[0:2], pkt.Seq)
		binary.BigEndian.PutUint16(buf[2:4], uint16(pkt.Type))
		return buf, nil

	case BlockConfigRequest:
		if pkt.ConfigVersion == 0 {
			buf := alloc(HeaderLen)
			binary.BigEndian.PutUint16(buf[0:2], pkt.Seq)
			binary.BigEndian.PutUint16(buf[2:4], uint16(pkt.Type))
			return buf, nil
		}
		buf := alloc(ConfigRequestVerLen)
		binary.BigEndian.PutUint16(buf[0:2], pkt.Seq)
		binary.BigEndian.PutUint16(buf[2:4], uint16(pkt.Type))
		binary.BigEndian.PutUint16(buf[4:ConfigRequestVerLen], pkt.ConfigVersion)
		return buf, nil

	case BlockConfigData:
		if pkt.Config == nil {
			return nil, errors.New("termproto: ConfigData packet missing Config struct")
		}
		buf := alloc(ConfigDataLen)
		binary.BigEndian.PutUint16(buf[0:2], pkt.Seq)
		binary.BigEndian.PutUint16(buf[2:4], uint16(BlockConfigData))
		copy(buf[4:8], pkt.Config.ServerIP[:])
		binary.BigEndian.PutUint32(buf[8:12], pkt.Config.GroupID)
		binary.BigEndian.PutUint32(buf[12:16], pkt.Config.DeviceRangeStart)
		binary.BigEndian.PutUint32(buf[16:20], pkt.Config.DeviceRangeEnd)
		binary.BigEndian.PutUint32(buf[20:24], pkt.Config.BPS)
		binary.BigEndian.PutUint32(buf[24:28], pkt.Config.Mode)
		binary.BigEndian.PutUint32(buf[28:32], pkt.Config.InterfaceType)
		binary.BigEndian.PutUint32(buf[32:36], pkt.Config.Flags)
		binary.BigEndian.PutUint32(buf[36:40], pkt.Config.PollTimeout)
		binary.BigEndian.PutUint32(buf[40:44], pkt.Config.Reserve1)
		binary.BigEndian.PutUint32(buf[44:48], pkt.Config.Reserve2)
		binary.BigEndian.PutUint32(buf[48:52], pkt.Config.Reserve3)
		binary.BigEndian.PutUint32(buf[52:56], pkt.Config.Reserve4)
		return buf, nil

	case BlockDataEight:
		n := StatusLen
		if pkt.HasPayload {
			if len(pkt.RawPayload) > MaxDataEightPayload {
				return nil, fmt.Errorf("%w: %d bytes", ErrPayloadTooLarge, StatusLen+len(pkt.RawPayload)+1)
			}
			n += len(pkt.RawPayload) + 1
		}
		buf := alloc(n)
		binary.BigEndian.PutUint16(buf[0:2], pkt.Seq)
		binary.BigEndian.PutUint16(buf[2:4], uint16(BlockDataEight))
		copy(buf[4:StatusLen], pkt.StatusHeader[:])
		if pkt.HasPayload {
			copy(buf[StatusLen:StatusLen+len(pkt.RawPayload)], pkt.RawPayload)
			buf[n-1] = 0x00
		}
		return buf, nil

	case BlockDataEleven:
		// Reserve 1 byte for the mandatory trailing 0x00 NUL terminator within
		// the 512-byte UDP block limit (10B header + max 501B payload + 1B NUL).
		// Payloads of 502 bytes are intentionally rejected with ErrPayloadTooLarge
		// rather than emitting an unterminated 512-byte frame.
		if len(pkt.RawPayload) > MaxDataElevenPayload {
			return nil, fmt.Errorf("%w: %d bytes", ErrPayloadTooLarge, DataElevenHdr+len(pkt.RawPayload)+1)
		}
		n := DataElevenHdr + len(pkt.RawPayload) + 1
		buf := alloc(n)
		binary.BigEndian.PutUint16(buf[0:2], pkt.Seq)
		binary.BigEndian.PutUint16(buf[2:4], uint16(BlockDataEleven))
		binary.BigEndian.PutUint16(buf[4:6], pkt.LastRecvSeq)
		// bytes 6..7 remain 0
		binary.BigEndian.PutUint16(buf[8:10], pkt.DeviceID)
		copy(buf[DataElevenHdr:DataElevenHdr+len(pkt.RawPayload)], pkt.RawPayload)
		buf[n-1] = 0x00
		return buf, nil

	case BlockDataTwelve:
		// Reserve 1 byte for the mandatory trailing 0x00 NUL terminator within
		// the 512-byte UDP block limit (6B header + max 505B payload + 1B NUL).
		if len(pkt.RawPayload) > MaxDataTwelvePayload {
			return nil, fmt.Errorf("%w: %d bytes", ErrPayloadTooLarge, DataTwelveHdr+len(pkt.RawPayload)+1)
		}
		n := DataTwelveHdr + len(pkt.RawPayload) + 1
		buf := alloc(n)
		binary.BigEndian.PutUint16(buf[0:2], pkt.Seq)
		binary.BigEndian.PutUint16(buf[2:4], uint16(BlockDataTwelve))
		binary.BigEndian.PutUint16(buf[4:6], pkt.DeviceID)
		copy(buf[DataTwelveHdr:DataTwelveHdr+len(pkt.RawPayload)], pkt.RawPayload)
		buf[n-1] = 0x00
		return buf, nil

	case BlockDataAck:
		if len(pkt.DialogAnswer) > MaxDataAckDialogLen {
			return nil, fmt.Errorf("%w: %d bytes", ErrPayloadTooLarge, DataAckHdr+len(pkt.DialogAnswer))
		}
		n := DataAckHdr + len(pkt.DialogAnswer)
		buf := alloc(n)
		binary.BigEndian.PutUint16(buf[0:2], pkt.Seq)
		binary.BigEndian.PutUint16(buf[2:4], uint16(BlockDataAck))
		binary.BigEndian.PutUint16(buf[4:DataAckHdr], pkt.AckStatus)
		copy(buf[DataAckHdr:], pkt.DialogAnswer)
		return buf, nil

	case BlockEncConfigRequest, BlockEncDataEight, BlockEncDataAck:
		return nil, fmt.Errorf("%w: encrypted block 0x%04x", ErrUnsupportedType, uint16(pkt.Type))

	default:
		return nil, fmt.Errorf("%w: 0x%04x", ErrUnsupportedType, uint16(pkt.Type))
	}
}
