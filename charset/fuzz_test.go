package charset

import (
	"bufio"
	"bytes"
	"testing"
)

func FuzzCharsetCodecs(f *testing.F) {
	f.Add([]byte("Hello ÄÖÜäöüß"))
	f.Add([]byte{0x00, '<', 0x00, 'A', 0x00, 'C', 0x00, 'K', 0x00, '>', 0x00, '\r', 0x00, '\n'})
	f.Add([]byte{0xFF, 0xFE, 'A', 0x00, 'B', 0x00})
	f.Add([]byte{0xFE, 0xFF, 0x00, 'A', 0x00, '\n'})
	f.Add([]byte{})

	const maxFuzzLineBytes = 4096
	f.Fuzz(func(t *testing.T, data []byte) {
		// 1. ISO-8859-1 round-trip must be exact for any raw byte slice.
		decodedISO := Decode(data, ISO88591)
		reencISO := Encode(decodedISO, ISO88591)
		if !bytes.Equal(data, reencISO) {
			t.Fatalf("ISO-8859-1 round-trip mismatch: %x -> %x", data, reencISO)
		}

		// 2. DIN66003, UTF-16BE, UTF-16LE, and bounded ReadUTF16BELine must never panic.
		_ = Encode(Decode(data, DIN66003), DIN66003)
		_ = DecodeUTF16BE(data)
		_ = DecodeUTF16LE(data)
		_ = EncodeUTF16BE(decodedISO)
		_ = EncodeUTF16LEWithBOM(decodedISO)
		var scratch []byte
		const maxLeadingNULs = 4
		_, _ = ReadUTF16BELine(bufio.NewReader(bytes.NewReader(data)), maxFuzzLineBytes, maxLeadingNULs, &scratch)
	})
}
