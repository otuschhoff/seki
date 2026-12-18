package helperxml

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/orders"
)

func TestServerRejectsOversizedSingleLineFrame(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	b := &stubBackend{clients: []string{"EXAMPLE"}}
	srv := NewServer("127.0.0.1:0", b, b, logger)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	// Send > maxFrameBytes without any newline to verify LimitedReader bounds memory.
	huge := strings.Repeat("A", maxFrameBytes+128)
	_, _ = conn.Write([]byte(huge))
	reply, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("expected NACK reply before close, got err: %v", err)
	}
	if !strings.Contains(reply, `Status="NACK"`) || !strings.Contains(reply, "frame too large") {
		t.Fatalf("unexpected reply for oversized frame: %q", reply)
	}
}

func TestServerHandlesMultiLineNestedOrderFrame(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	b := &stubBackend{
		clients: []string{"EXAMPLE"},
		streams: []string{"STREAM01"},
		order:   orders.Order{ID: "ORDER_42", State: orders.StateFinishedOK},
		hasOrd:  true,
	}
	srv := NewServer("127.0.0.1:0", b, b, logger)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	// Exact multi-line wire format sent by TimeAccess LegacyBridge (legacy-xml-client):
	// nested <Order .../> contains "/>" before </HelperCommand>.
	frame := "<?xml version=\"1.0\"?>\r\n" +
		"<HelperCommand Command=\"WriteOrderDirect\" Client=\"EXAMPLE\" Stream=\"STREAM01\">\r\n" +
		"<Order Command=\"DateTimeWrite\" Subcommand=\"SystemSeconds\" GID=\"*\" DID=\"*\" File=\"\"/>\r\n" +
		"</HelperCommand>\r\n"
	if _, err := conn.Write([]byte(frame)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	reply, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("ReadString: %v", err)
	}
	if !strings.Contains(reply, `Status="ACK"`) || !strings.Contains(reply, `SectionName="ORDER_42"`) {
		t.Fatalf("unexpected reply for multi-line nested Order frame: %q", reply)
	}
	if b.lastReq.OrderType != "DateTimeWrite" || b.lastReq.GID != -1 || b.lastReq.DID != -1 {
		t.Fatalf("unexpected parsed OrderRequest: %+v", b.lastReq)
	}
}

func TestServerHandlesUTF16BELegacyBridgeFlow(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	b := &stubBackend{
		clients: []string{"EXAMPLE"},
		streams: []string{"STREAM00", "STREAM01"},
		order:   orders.Order{ID: "ORDER_20261218190357803", State: orders.StateFinishedOK},
		hasOrd:  true,
	}
	srv := NewServer("127.0.0.1:0", b, b, logger)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	r := bufio.NewReader(conn)
	sendUTF16 := func(xmlReq string) string {
		t.Helper()
		if _, err := conn.Write(charset.EncodeUTF16BE(xmlReq)); err != nil {
			t.Fatalf("Write UTF-16BE: %v", err)
		}
		var raw []byte
		var pair [2]byte
		for {
			if _, err := io.ReadFull(r, pair[:]); err != nil {
				t.Fatalf("ReadFull UTF-16BE reply: %v", err)
			}
			raw = append(raw, pair[0], pair[1])
			if pair[0] == 0x00 && pair[1] == '\n' {
				return charset.DecodeUTF16BE(raw)
			}
		}
	}

	reply1 := sendUTF16("<?xml version=\"1.0\"?>\r\n<HelperCommand Command=\"ReadClients\"/>\r\n")
	if !strings.Contains(reply1, `Status="ACK"`) || !strings.Contains(reply1, `ClientName="EXAMPLE"`) {
		t.Fatalf("ReadClients UTF-16BE reply=%q", reply1)
	}
	reply2 := sendUTF16("<?xml version=\"1.0\"?>\r\n" +
		"<HelperCommand Command=\"WriteOrderDirect\" Client=\"EXAMPLE\" Stream=\"STREAM01\">\r\n" +
		"<Order Command=\"ParameterDownload\" Extension=\"IgnoreProgramNumber,RemoveHostSection\" GID=\"1\" DID=\"0\" File=\"C:\\Terminaldaten\\ZUTRITT.256\"/>\r\n" +
		"</HelperCommand>\r\n")
	if !strings.Contains(reply2, `Status="ACK"`) || !strings.Contains(reply2, `SectionName="ORDER_20261218190357803"`) {
		t.Fatalf("WriteOrderDirect UTF-16BE reply=%q", reply2)
	}
	if b.lastReq.OrderType != "ParameterDownload" || b.lastReq.GID != 1 || b.lastReq.DID != 0 {
		t.Fatalf("unexpected OrderRequest: %+v", b.lastReq)
	}
}
