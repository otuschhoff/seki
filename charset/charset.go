// Package charset provides bidirectional ISO-8859-1 and DIN66003
// conversion for TermProto UDP terminal payloads.
package charset

import (
	"encoding/binary"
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

// AppendUTF16BE appends the UTF-16 Big-Endian encoding of s to dst and returns the extended slice.
func AppendUTF16BE(dst []byte, s string) []byte {
	for _, r := range s {
		if r <= 0xFFFF && (r < 0xD800 || r > 0xDFFF) {
			dst = append(dst, byte(r>>8), byte(r))
			continue
		}
		r1, r2 := utf16.EncodeRune(r)
		dst = append(dst, byte(r1>>8), byte(r1), byte(r2>>8), byte(r2))
	}
	return dst
}

// DecodeUTF16BE decodes UTF-16 Big-Endian bytes (stripping an optional 0xFE 0xFF BOM)
// into a UTF-8 Go string. A trailing odd byte is ignored.
func DecodeUTF16BE(raw []byte) string {
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		raw = raw[2:]
	}
	n := len(raw) / 2
	if n == 0 {
		return ""
	}
	// Fast path for pure 7-bit ASCII UTF-16BE (common for XML commands and <ACK>).
	allASCII := true
	for i := 0; i < n; i++ {
		if raw[i*2] != 0x00 || raw[i*2+1] >= utf8.RuneSelf {
			allASCII = false
			break
		}
	}
	if allASCII {
		out := make([]byte, n)
		for i := 0; i < n; i++ {
			out[i] = raw[i*2+1]
		}
		return string(out)
	}
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = binary.BigEndian.Uint16(raw[i*2:])
	}
	return string(utf16.Decode(u16))
}
