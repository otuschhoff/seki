// Package charset provides bidirectional ISO-8859-1 and DIN66003
// conversion for TermProto UDP terminal payloads.
package charset

import (
	"strings"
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
