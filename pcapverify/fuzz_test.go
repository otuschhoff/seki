package pcapverify

import (
	"encoding/binary"
	"testing"

	"github.com/otuschhoff/seki/termproto"
)

func FuzzVerifyAndDecodeBytes(f *testing.F) {
	p1, _ := TermProto.Encode(TermProto.Packet{Seq: 1, Type: TermProto.BlockDataEight, HasPayload: true, RawPayload: []byte("@@ B0000113")})
	ethFrame := wrapEthernet(etherTypeIPv4, nil, buildIPv4UDPPacket(p1, 30464, 30464, 0, 0))
	f.Add(buildPCAPNGCapture(binary.LittleEndian, linkTypeEthernet, [][]byte{ethFrame}, nil))
	f.Add(buildPCAPNGCapture(binary.BigEndian, linkTypeEthernet, [][]byte{ethFrame}, [][]byte{ethFrame}))
	f.Add([]byte{})
	f.Add([]byte{0xd4, 0xc3, 0xb2, 0xa1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})

	f.Fuzz(func(t *testing.T, raw []byte) {
		rep, decoded, err := VerifyAndDecodeBytes(raw, 30464)
		if err != nil {
			return
		}
		if rep.UDPMatched != len(decoded) {
			t.Fatalf("UDPMatched=%d != len(decoded)=%d", rep.UDPMatched, len(decoded))
		}
		if rep.DecodedOK+len(rep.DecodeErrors) != rep.UDPMatched {
			t.Fatalf("DecodedOK(%d) + DecodeErrors(%d) != UDPMatched(%d)", rep.DecodedOK, len(rep.DecodeErrors), rep.UDPMatched)
		}
		if rep.RoundTripExact > rep.DecodedOK {
			t.Fatalf("RoundTripExact(%d) > DecodedOK(%d)", rep.RoundTripExact, rep.DecodedOK)
		}
	})
}
