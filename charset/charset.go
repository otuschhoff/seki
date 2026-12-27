// Package charset provides bidirectional ISO-8859-1 and DIN66003
// conversion for TermProto UDP terminal payloads.
package charset

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Encoding identifies the character encoding used by a TermProto terminal.
type Encoding string

const (
	// ISO88591 is standard Latin-1 (single-byte 0x00..0xFF).
	ISO88591 Encoding = "ISO-8859-1"
	// DIN66003 maps German umlauts/eszett onto legacy 7-bit DIN 66003
	// positions used by 7-bit DIN 66003 TermProto-compatible terminals.
	DIN66003 Encoding = "DIN66003"
)

// din66003ToRune maps 7-bit German DIN 66003 special bytes to Unicode.
var din66003ToRune = map[byte]rune{
	0x5B: 'Ä', // '['
	0x5C: 'Ö', // '\'
	0x5D: 'Ü', // ']'
	0x7B: 'ä', // '{'
	0x7C: 'ö', // '|'
	0x7D: 'ü', // '}'
	0x7E: 'ß', // '~'
}

var runeToDIN66003 = map[rune]byte{
	'Ä': 0x5B,
	'Ö': 0x5C,
	'Ü': 0x5D,
	'ä': 0x7B,
	'ö': 0x7C,
	'ü': 0x7D,
	'ß': 0x7E,
}

// Decode converts raw terminal bytes into a UTF-8 Go string using enc.
func Decode(raw []byte, enc Encoding) string {
	if enc != DIN66003 && isASCIIBytes(raw) {
		return string(raw)
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, c := range raw {
		if enc == DIN66003 {
			if r, ok := din66003ToRune[c]; ok {
				b.WriteRune(r)
				continue
			}
		}
		b.WriteRune(rune(c)) // ISO-8859-1 byte maps 1:1 to U+0000..U+00FF
	}
	return b.String()
}

// Encode converts a UTF-8 Go string into raw terminal bytes using enc.
// Runes outside the target encoding are replaced with '?'.
func Encode(s string, enc Encoding) []byte {
	if enc != DIN66003 && isASCIIString(s) {
		return []byte(s)
	}
	out := make([]byte, 0, len(s))
	for len(s) > 0 {
		r, sz := utf8.DecodeRuneInString(s)
		s = s[sz:]
		if enc == DIN66003 {
			if b, ok := runeToDIN66003[r]; ok {
				out = append(out, b)
				continue
			}
		}
		if r >= 0 && r <= 0xFF {
			out = append(out, byte(r))
		} else {
			out = append(out, '?')
		}
	}
	return out
}

func isASCIIBytes(b []byte) bool {
	for _, c := range b {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// EncodeUTF16BE encodes a UTF-8 Go string into UTF-16 Big-Endian bytes without a BOM,
// matching .NET's Encoding.BigEndianUnicode used by TimeAccess LegacyBridge on TCP :3001 and :3005.
func EncodeUTF16BE(s string) []byte {
	return AppendUTF16BE(make([]byte, 0, len(s)*2), s)
}

const (
	utf16MaxBMP   = 0xFFFF
	utf16SurrLo   = 0xD800
	utf16SurrHi   = 0xDFFF
	utf16UnitMask = 0xFFFF
)

// AppendUTF16BE appends the UTF-16 Big-Endian encoding of s to dst and returns the extended slice.
func AppendUTF16BE(dst []byte, s string) []byte {
	for _, r := range s {
		if r >= 0 && r <= utf16MaxBMP && (r < utf16SurrLo || r > utf16SurrHi) {
			dst = binary.BigEndian.AppendUint16(dst, uint16(r))
			continue
		}
		r1, r2 := utf16.EncodeRune(r)
		dst = binary.BigEndian.AppendUint16(dst, uint16(r1&utf16UnitMask))
		dst = binary.BigEndian.AppendUint16(dst, uint16(r2&utf16UnitMask))
	}
	return dst
}

// DecodeUTF16BE decodes UTF-16 Big-Endian bytes (stripping an optional 0xFE 0xFF BOM)
// into a UTF-8 Go string. A trailing odd byte is ignored.
func DecodeUTF16BE(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		raw = raw[2:]
	}
	n := len(raw) / 2
	if n == 0 {
		return ""
	}
	// Fast path for pure 7-bit ASCII UTF-16BE (common for XML commands and <ACK>).
	allASCII := true
	for i := range n {
		if raw[i*2] != 0x00 || raw[i*2+1] >= utf8.RuneSelf {
			allASCII = false
			break
		}
	}
	if allASCII {
		out := make([]byte, n)
		for i := range n {
			out[i] = raw[i*2+1]
		}
		return string(out)
	}
	var stackU16 [128]uint16
	var u16 []uint16
	if n <= len(stackU16) {
		u16 = stackU16[:n]
	} else {
		u16 = make([]uint16, n)
	}
	for i := range n {
		u16[i] = binary.BigEndian.Uint16(raw[i*2:])
	}
	return string(utf16.Decode(u16))
}

// DecodeUTF16LE decodes UTF-16 Little-Endian bytes (stripping an optional 0xFF 0xFE BOM)
// into a UTF-8 Go string. A trailing odd byte is ignored.
func DecodeUTF16LE(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		raw = raw[2:]
	}
	n := len(raw) / 2
	if n == 0 {
		return ""
	}
	var stackU16 [128]uint16
	var u16 []uint16
	if n <= len(stackU16) {
		u16 = stackU16[:n]
	} else {
		u16 = make([]uint16, n)
	}
	for i := range n {
		u16[i] = binary.LittleEndian.Uint16(raw[i*2:])
	}
	return string(utf16.Decode(u16))
}

// EncodeUTF16LEWithBOM encodes s as UTF-16 Little-Endian prefixed with a 0xFF 0xFE BOM,
// matching LegacyBridge's PARA.rec and ZUTRITT.* staging files.
func EncodeUTF16LEWithBOM(s string) []byte {
	out := make([]byte, 2, 2+len(s)*2)
	out[0], out[1] = 0xFF, 0xFE
	for _, r := range s {
		if r >= 0 && r <= utf16MaxBMP && (r < utf16SurrLo || r > utf16SurrHi) {
			out = binary.LittleEndian.AppendUint16(out, uint16(r))
			continue
		}
		r1, r2 := utf16.EncodeRune(r)
		out = binary.LittleEndian.AppendUint16(out, uint16(r1&utf16UnitMask))
		out = binary.LittleEndian.AppendUint16(out, uint16(r2&utf16UnitMask))
	}
	return out
}

// ReadUTF16BELine reads a single newline-terminated UTF-16 Big-Endian line from r,
// bounding both total wire byte length (maxBytes) and leading NUL code-unit padding
// (maxLeadingNULs, e.g. trailing 0x00 0x00 left by LegacyBridge's 16-byte "<ACK>\r\n\0").
// If scratch is non-nil, its backing array is reused across calls to reduce allocations.
func ReadUTF16BELine(r *bufio.Reader, maxBytes, maxLeadingNULs int, scratch *[]byte) (string, error) {
	var stackBuf [128]byte
	var raw []byte
	if scratch != nil {
		raw = (*scratch)[:0]
	} else {
		raw = stackBuf[:0]
	}
	var pair [2]byte
	leadingNULs := 0
	for len(raw) < maxBytes {
		if _, err := io.ReadFull(r, pair[:]); err != nil {
			if scratch != nil {
				*scratch = raw
			}
			return "", err
		}
		if len(raw) == 0 && pair[0] == 0x00 && pair[1] == 0x00 {
			leadingNULs++
			if leadingNULs > maxLeadingNULs {
				if scratch != nil {
					*scratch = raw
				}
				return "", errors.New("UTF-16BE line exceeded max leading NUL padding")
			}
			continue
		}
		raw = append(raw, pair[0], pair[1])
		if pair[0] == 0x00 && pair[1] == '\n' {
			if scratch != nil {
				*scratch = raw
			}
			return DecodeUTF16BE(raw), nil
		}
	}
	if scratch != nil {
		*scratch = raw
	}
	return "", errors.New("UTF-16BE line exceeded max length")
}
