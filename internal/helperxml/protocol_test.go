package helperxml

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/otuschhoff/seki/internal/orders"
)

type stubBackend struct {
	clients []string
	streams []string
	order   orders.Order
	hasOrd  bool
	err     error
	lastReq orders.OrderRequest
	lastRec string
}

func (s *stubBackend) Clients() []string       { return s.clients }
func (s *stubBackend) Streams(string) []string { return s.streams }
func (s *stubBackend) StartStream(context.Context, string, string) error {
	return s.err
}
func (s *stubBackend) SendDataRecord(_ context.Context, _, _ string, _, _ int, rec string) error {
	s.lastRec = rec
	return s.err
}
func (s *stubBackend) SubmitOrder(_ context.Context, req orders.OrderRequest) (orders.Order, error) {
	s.lastReq = req
	return s.order, s.err
}
func (s *stubBackend) ReadOrderStatus(string, string, string) (orders.Order, bool) {
	return s.order, s.hasOrd
}
func (s *stubBackend) ListOrders(string, string) []orders.Order {
	if !s.hasOrd {
		return nil
	}
	return []orders.Order{s.order}
}
func (s *stubBackend) DeleteOrderFile(string, string) error { return s.err }

func TestHandlerCommands(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	b := &stubBackend{
		clients: []string{"EXAMPLE"},
		streams: []string{"STREAM01"},
		order: orders.Order{
			ID:    "ORDER_1",
			State: orders.StateFinishedOK,
		},
		hasOrd: true,
	}
	h := NewHandler(b, b, logger)

	cases := []struct {
		name    string
		xml     string
		wantSub string
	}{
		{"malformed", `<HelperCommand`, `Status="NACK"`},
		{"unsupported", `<HelperCommand Command="Bogus"/>`, `Status="NACK"`},
		{"ReadClients", `<HelperCommand Command="ReadClients"/>`, `EXAMPLE`},
		{"ReadStreams", `<HelperCommand Command="ReadStreams" Client="EXAMPLE"/>`, `STREAM01`},
		{"StartStream", `<HelperCommand Command="StartStream" Client="EXAMPLE" Stream="STREAM01"/>`, `Status="ACK"`},
		{"WriteOrderDirect-body", `<HelperCommand Command="WriteOrderDirect" Client="EXAMPLE" Stream="STREAM01">File=C:\Terminaldaten\SEND.REC` + "\n" + `Type=MasterRecordDownload` + "\n" + `GID=1` + "\n" + `DID=0</HelperCommand>`, `OrderID="ORDER_1"`},
		{"ReadOrderStatus", `<HelperCommand Command="ReadOrderStatus" Client="EXAMPLE" Stream="STREAM01"/>`, `FinishedOK`},
		{"ReadOrders", `<HelperCommand Command="ReadOrders" Client="EXAMPLE" Stream="STREAM01"/>`, `ORDER_1=FinishedOK`},
		{"DeleteOrderFile", `<HelperCommand Command="DeleteOrderFile" Client="EXAMPLE" Stream="STREAM01"/>`, `Status="ACK"`},
		{"SendDataRecord", `<HelperCommand Command="SendDataRecord" Client="EXAMPLE" Stream="STREAM01" GID="0" DID="0" Record="@@ &gt;9"/>`, `Status="ACK"`},
		{"SendDataRecord-badGID", `<HelperCommand Command="SendDataRecord" Client="EXAMPLE" Stream="STREAM01" GID="99" DID="0" Record="@@ &gt;9"/>`, `Status="NACK"`},
		{"SendDataRecord-nonIntDID", `<HelperCommand Command="SendDataRecord" Client="EXAMPLE" Stream="STREAM01" GID="0" DID="abc" Record="@@ &gt;9"/>`, `Status="NACK"`},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := h.HandleXML(ctx, tc.xml)
			if !strings.Contains(got, tc.wantSub) {
				t.Fatalf("HandleXML(%s) = %q, want substring %q", tc.name, got, tc.wantSub)
			}
		})
	}

	if b.lastReq.File != `C:\Terminaldaten\SEND.REC` || b.lastReq.GID != 1 || b.lastReq.DID != 0 {
		t.Fatalf("unexpected parsed OrderRequest: %+v", b.lastReq)
	}

	// Verify NACK on backend error.
	b.err = errors.New("boom")
	if got := h.HandleXML(ctx, `<HelperCommand Command="DeleteOrderFile" Client="EXAMPLE" Stream="STREAM01"/>`); !strings.Contains(got, `Status="NACK"`) {
		t.Fatalf("expected NACK on error, got %q", got)
	}
}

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
