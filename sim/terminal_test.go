package sim

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/otuschhoff/seki/termproto"
)

func TestTerminalRoundTripAndAck(t *testing.T) {
	t.Parallel()
	srvConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer srvConn.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	term, err := NewTerminal("127.0.0.1:0", srvConn.LocalAddr().String(), logger)
	if err != nil {
		t.Fatalf("NewTerminal: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	term.Start(ctx)
	defer term.Stop()

	if err := term.SendConfigRequest(1); err != nil {
		t.Fatalf("SendConfigRequest: %v", err)
	}
	buf := make([]byte, 1024)
	_ = srvConn.SetReadDeadline(time.Now().Add(time.Second))
	n, from, err := srvConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("ReadFromUDP: %v", err)
	}
	pkt, err := TermProto.Decode(buf[:n])
	if err != nil || pkt.Type != TermProto.BlockConfigRequest || pkt.ConfigVersion != 1 {
		t.Fatalf("unexpected ConfigRequest: pkt=%+v err=%v", pkt, err)
	}

	// Send DataEleven to simulated terminal and verify DataAck with AckStatusOK (0x0003).
	rawCmd, err := TermProto.Encode(TermProto.Packet{
		Seq:        7,
		Type:       TermProto.BlockDataEleven,
		HasPayload: true,
		RawPayload: []byte("@@ T8"),
	})
	if err != nil {
		t.Fatalf("Encode DataEleven: %v", err)
	}
	if _, err := srvConn.WriteToUDP(rawCmd, from); err != nil {
		t.Fatalf("WriteToUDP: %v", err)
	}
	n, _, err = srvConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("ReadFromUDP DataAck: %v", err)
	}
	ack, err := TermProto.Decode(buf[:n])
	if err != nil || ack.Type != TermProto.BlockDataAck || ack.Seq != 7 || ack.AckStatus != TermProto.AckStatusOK {
		t.Fatalf("unexpected DataAck: pkt=%+v err=%v", ack, err)
	}

	_, recs, _, _ := term.Snapshot()
	if len(recs) != 1 || recs[0] != "@@ T8" {
		t.Fatalf("Snapshot recs=%v, want [@@ T8]", recs)
	}
}
