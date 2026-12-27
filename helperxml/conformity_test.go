package helperxml

import (
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/orders"
)

type richStubBackend struct {
	mu          sync.Mutex
	clients     []string
	streams     []string
	ordersList  []orders.Order
	orderByID   map[string]orders.Order
	lastReq     orders.OrderRequest
	lastRec     string
	lastGID     int
	lastDID     int
	panicOnCall bool
	err         error
}

func (b *richStubBackend) Clients() []string {
	if b.panicOnCall {
		panic("boom in Clients")
	}
	return b.clients
}

func (b *richStubBackend) Streams(string) []string {
	if b.panicOnCall {
		panic("boom in Streams")
	}
	return b.streams
}

func (b *richStubBackend) StartStream(context.Context, string, string) error {
	if b.panicOnCall {
		panic("boom in StartStream")
	}
	return b.err
}

func (b *richStubBackend) SendDataRecord(_ context.Context, _, _ string, gid, did int, rec string) error {
	if b.panicOnCall {
		panic("boom in SendDataRecord")
	}
	b.mu.Lock()
	b.lastGID = gid
	b.lastDID = did
	b.lastRec = rec
	b.mu.Unlock()
	return b.err
}

func (b *richStubBackend) SubmitOrder(_ context.Context, req orders.OrderRequest) (orders.Order, error) {
	if b.panicOnCall {
		panic("boom in SubmitOrder")
	}
	b.mu.Lock()
	b.lastReq = req
	b.mu.Unlock()
	if b.err != nil {
		return orders.Order{}, b.err
	}
	return orders.Order{ID: "ORDER_20261227204900001", State: orders.StatePending}, nil
}

func (b *richStubBackend) ReadOrderStatus(_, _, id string) (orders.Order, bool) {
	if b.panicOnCall {
		panic("boom in ReadOrderStatus")
	}
	if id == "" && len(b.ordersList) > 0 {
		return b.ordersList[0], true
	}
	o, ok := b.orderByID[id]
	return o, ok
}

func (b *richStubBackend) ListOrders(string, string) []orders.Order {
	if b.panicOnCall {
		panic("boom in ListOrders")
	}
	return b.ordersList
}

func (b *richStubBackend) DeleteOrderFile(string, string) error {
	if b.panicOnCall {
		panic("boom in DeleteOrderFile")
	}
	return b.err
}

func parseAnswer(t *testing.T, raw string) Answer {
	t.Helper()
	if !strings.HasPrefix(raw, xmlHeader) {
		t.Fatalf("answer missing XML declaration prefix %q: %q", xmlHeader, raw)
	}
	var ans Answer
	dec := xml.NewDecoder(strings.NewReader(raw))
	dec.CharsetReader = passthroughCharsetReader
	if err := dec.Decode(&ans); err != nil {
		t.Fatalf("decode answer XML %q: %v", raw, err)
	}
	return ans
}

// TestHandleXMLCharsetDeclarationsAndLatin1Conformity verifies that Helper XML
// requests carrying ISO-8859-1, Windows-1252, UTF-16, or raw Latin-1 high bytes
// (e.g. German umlauts in Windows paths) decode cleanly while unknown encodings
// return a well-formed NACK.
func TestHandleXMLCharsetDeclarationsAndLatin1Conformity(t *testing.T) {
	t.Parallel()
	b := &richStubBackend{clients: []string{"EXAMPLE"}}
	h := NewHandler(b, b, slog.New(slog.DiscardHandler))

	for _, enc := range []string{"iso-8859-1", "ISO-8859-1", "latin1", "windows-1252", "utf-16", "UTF-16BE", "utf-8"} {
		t.Run("encoding-"+enc, func(t *testing.T) {
			req := `<?xml version="1.0" encoding="` + enc + `"?><HelperCommand Command="ReadClients"/>`
			ans := parseAnswer(t, h.HandleXML(t.Context(), req))
			if ans.Status != statusACK || len(ans.Clients) != 1 || ans.Clients[0].ClientName != "EXAMPLE" {
				t.Fatalf("encoding %q: got %+v", enc, ans)
			}
		})
	}

	// Raw ISO-8859-1 bytes (0xFC = 'ü', 0xDF = 'ß') in a Windows staging path.
	rawLatin1 := "<?xml version=\"1.0\" encoding=\"iso-8859-1\"?>" +
		"<HelperCommand Command=\"WriteOrderDirect\" Client=\"EXAMPLE\" Stream=\"STREAM01\">" +
		"<Order Command=\"ParameterDownload\" GID=\"1\" DID=\"0\" File=\"C:\\B\xfcro\\Stra\xdfe\\ZUTRITT.256\"/>" +
		"</HelperCommand>"
	ans := parseAnswer(t, h.HandleXML(t.Context(), rawLatin1))
	if ans.Status != statusACK {
		t.Fatalf("raw Latin-1 WriteOrderDirect NACKed: %+v", ans)
	}
	if want := `C:\Büro\Straße\ZUTRITT.256`; b.lastReq.File != want {
		t.Fatalf("decoded File=%q, want %q", b.lastReq.File, want)
	}

	// Unsupported encoding must return NACK.
	badEnc := `<?xml version="1.0" encoding="ebcdic-cp-us"?><HelperCommand Command="ReadClients"/>`
	ans = parseAnswer(t, h.HandleXML(t.Context(), badEnc))
	if ans.Status != statusNACK || !strings.Contains(ans.Message, "unsupported XML encoding") {
		t.Fatalf("expected NACK for unsupported encoding, got %+v", ans)
	}
}

// TestHandleXMLDisablesCustomEntities verifies that internal DTD entity expansion
// (XXE / billion-laughs style payloads) is rejected cleanly with NACK.
func TestHandleXMLDisablesCustomEntities(t *testing.T) {
	t.Parallel()
	b := &richStubBackend{clients: []string{"EXAMPLE"}}
	h := NewHandler(b, b, slog.New(slog.DiscardHandler))

	xxe := `<?xml version="1.0"?>` +
		`<!DOCTYPE foo [<!ENTITY secret "EXFIL">]>` +
		`<HelperCommand Command="SendDataRecord" Client="EXAMPLE" Stream="STREAM01" GID="0" DID="0" Record="&secret;"/>`
	ans := parseAnswer(t, h.HandleXML(t.Context(), xxe))
	if ans.Status != statusNACK {
		t.Fatalf("expected NACK for custom XML entity, got %+v", ans)
	}
	if b.lastRec != "" {
		t.Fatalf("SendDataRecord must not execute on entity error, got rec=%q", b.lastRec)
	}
}

// TestHandleXMLOrderGIDDIDValidationAndPrecedence verifies strict TermProto [0..63]
// GID/DID validation (never silently degrading invalid values to wildcard -1),
// strict <Order> > <HelperCommand> > INI body precedence, and inline Data forwarding.
func TestHandleXMLOrderGIDDIDValidationAndPrecedence(t *testing.T) {
	t.Parallel()
	b := &richStubBackend{}
	h := NewHandler(b, b, slog.New(slog.DiscardHandler))

	invalidCases := []struct {
		name string
		xml  string
	}{
		{"gid-over-63", `<HelperCommand Command="WriteOrderDirect" Client="C" Stream="S"><Order Command="ParameterDownload" GID="64" DID="0" File="ZUTRITT.0"/></HelperCommand>`},
		{"gid-negative", `<HelperCommand Command="WriteOrderDirect" Client="C" Stream="S"><Order Command="ParameterDownload" GID="-1" DID="0" File="ZUTRITT.0"/></HelperCommand>`},
		{"gid-alpha", `<HelperCommand Command="WriteOrderDirect" Client="C" Stream="S"><Order Command="ParameterDownload" GID="1x" DID="0" File="ZUTRITT.0"/></HelperCommand>`},
		{"did-over-63", `<HelperCommand Command="WriteOrderDirect" Client="C" Stream="S"><Order Command="ParameterDownload" GID="0" DID="99" File="ZUTRITT.0"/></HelperCommand>`},
		{"did-alpha-body", `<HelperCommand Command="WriteOrder" Client="C" Stream="S">File=SEND.REC` + "\n" + `DID=bad</HelperCommand>`},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			ans := parseAnswer(t, h.HandleXML(t.Context(), tc.xml))
			if ans.Status != statusNACK {
				t.Fatalf("%s: expected NACK, got %+v", tc.name, ans)
			}
		})
	}

	// Strict precedence: <Order> beats <HelperCommand> attrs which beat INI body.
	// Explicit GID="*" on <Order> must NOT be overwritten by body "GID=5".
	precedenceXML := `<HelperCommand Command="WriteOrderOverwriteDirect" Client="EXAMPLE" Stream="STREAM01" Type="WrongType" File="WRONG.REC" GID="9" DID="8">` +
		`<Order Command="TransparentDataDownload" Subcommand="T1" GID="*" DID="63" File="INLINE.REC" Data="@@ >9"/>` +
		"\nFile=BODY.REC\nGID=5\nDID=4\nData=BODYDATA\n" +
		`</HelperCommand>`
	ans := parseAnswer(t, h.HandleXML(t.Context(), precedenceXML))
	if ans.Status != statusACK {
		t.Fatalf("precedence order NACKed: %+v", ans)
	}
	if b.lastReq.OrderType != "TransparentDataDownload" ||
		b.lastReq.Subcommand != "T1" ||
		b.lastReq.File != "INLINE.REC" ||
		b.lastReq.GID != wildcardID ||
		b.lastReq.DID != 63 ||
		string(b.lastReq.Data) != "@@ >9" {
		t.Fatalf("unexpected OrderRequest precedence result: %+v (data=%q)", b.lastReq, string(b.lastReq.Data))
	}

	// Boundary GID=0, DID=0 via <HelperCommand> attributes and INI body Data fallback
	// (including XML entity unescaping in chardata body).
	attrFallbackXML := `<HelperCommand Command="WriteOrderOverwrite" Client="EXAMPLE" Stream="STREAM01" Type="ParameterDownload" GID="0" DID="0">File=C:\A &amp; B\ZUTRITT.0` + "\n" + `Data=A@ &gt;9</HelperCommand>`
	ans = parseAnswer(t, h.HandleXML(t.Context(), attrFallbackXML))
	if ans.Status != statusACK || b.lastReq.GID != 0 || b.lastReq.DID != 0 || b.lastReq.File != `C:\A & B\ZUTRITT.0` || string(b.lastReq.Data) != "A@ >9" {
		t.Fatalf("attribute/body fallback failed: ans=%+v req=%+v", ans, b.lastReq)
	}
}

// TestHandleXMLReadOrdersExecutedFilteringAndErrorDetails verifies semantic
// distinction between ReadOrders / ReadOrdersComplete (all orders) and
// ReadOrdersExecuted (only terminal FinishedOK / FinishedError orders), as well
// as OrderAnswer.Error emission and ReadRecentOrderStatus / OrderID lookup.
func TestHandleXMLReadOrdersExecutedFilteringAndErrorDetails(t *testing.T) {
	t.Parallel()
	list := []orders.Order{
		{ID: "ORDER_4", State: orders.StatePending},
		{ID: "ORDER_3", State: orders.StateRunning},
		{ID: "ORDER_2", State: orders.StateFinishedOK, ErrorMessage: "ignored-when-ok"},
		{ID: "ORDER_1", State: orders.StateFinishedError, ErrorMessage: "terminal timeout"},
	}
	b := &richStubBackend{
		ordersList: list,
		orderByID:  map[string]orders.Order{"ORDER_1": list[3], "ORDER_2": list[2]},
	}
	h := NewHandler(b, b, slog.New(slog.DiscardHandler))

	for _, cmd := range []string{cmdReadOrders, cmdReadOrdersComplete} {
		ans := parseAnswer(t, h.HandleXML(t.Context(), `<HelperCommand Command="`+cmd+`" Client="C" Stream="S"/>`))
		if ans.Status != statusACK || len(ans.Orders) != 4 {
			t.Fatalf("%s: expected 4 orders, got %+v", cmd, ans)
		}
	}

	execAns := parseAnswer(t, h.HandleXML(t.Context(), `<HelperCommand Command="ReadOrdersExecuted" Client="C" Stream="S"/>`))
	if execAns.Status != statusACK || len(execAns.Orders) != 2 {
		t.Fatalf("ReadOrdersExecuted: expected 2 finished orders, got %+v", execAns)
	}
	if execAns.Orders[0].SectionName != "ORDER_2" || execAns.Orders[0].Error != "" {
		t.Fatalf("FinishedOK order should omit Error, got %+v", execAns.Orders[0])
	}
	if execAns.Orders[1].SectionName != "ORDER_1" || execAns.Orders[1].Error != "terminal timeout" {
		t.Fatalf("FinishedError order should populate Error, got %+v", execAns.Orders[1])
	}

	// ReadRecentOrderStatus with empty Section returns most recent order.
	recent := parseAnswer(t, h.HandleXML(t.Context(), `<HelperCommand Command="ReadRecentOrderStatus" Client="C" Stream="S"/>`))
	if recent.Status != statusACK || len(recent.Orders) != 1 || recent.Orders[0].SectionName != "ORDER_4" {
		t.Fatalf("ReadRecentOrderStatus failed: %+v", recent)
	}

	// ReadOrderStatus using OrderID attribute fallback with whitespace.
	byID := parseAnswer(t, h.HandleXML(t.Context(), `<HelperCommand Command="ReadOrderStatus" Client="C" Stream="S" OrderID=" ORDER_1 "/>`))
	if byID.Status != statusACK || len(byID.Orders) != 1 || byID.Orders[0].Error != "terminal timeout" {
		t.Fatalf("ReadOrderStatus via OrderID failed: %+v", byID)
	}

	// Missing order returns NACK.
	missing := parseAnswer(t, h.HandleXML(t.Context(), `<HelperCommand Command="ReadOrderStatus" Client="C" Stream="S" Section="ORDER_MISSING"/>`))
	if missing.Status != statusNACK {
		t.Fatalf("expected NACK for missing order, got %+v", missing)
	}
}

// TestHandleXMLSendDataRecordValidation verifies empty-record rejection and
// body-content fallback on SendDataRecord.
func TestHandleXMLSendDataRecordValidation(t *testing.T) {
	t.Parallel()
	b := &richStubBackend{}
	h := NewHandler(b, b, slog.New(slog.DiscardHandler))

	emptyAns := parseAnswer(t, h.HandleXML(t.Context(), `<HelperCommand Command="SendDataRecord" Client="C" Stream="S" GID="0" DID="0"/>`))
	if emptyAns.Status != statusNACK || !strings.Contains(emptyAns.Message, "empty data record") {
		t.Fatalf("expected NACK for empty record, got %+v", emptyAns)
	}

	bodyAns := parseAnswer(t, h.HandleXML(t.Context(), `<HelperCommand Command="SendDataRecord" Client="C" Stream="S" GID="1" DID="2">  A@ &gt;9  </HelperCommand>`))
	if bodyAns.Status != statusACK || b.lastGID != 1 || b.lastDID != 2 || b.lastRec != "A@ >9" {
		t.Fatalf("SendDataRecord body fallback failed: ans=%+v gid=%d did=%d rec=%q", bodyAns, b.lastGID, b.lastDID, b.lastRec)
	}
}

// TestHandleXMLNilControllersNilContextAndPanicRecovery verifies that Handler
// proactively guards nil StreamController/OrderController, tolerates a nil ctx,
// and recovers panics from downstream controllers into well-formed NACK XML.
func TestHandleXMLNilControllersNilContextAndPanicRecovery(t *testing.T) {
	t.Parallel()

	// Nil controllers + nil logger must never panic.
	hNil := NewHandler(nil, nil, nil)
	var nilCtx context.Context
	ansStream := parseAnswer(t, hNil.HandleXML(nilCtx, `<HelperCommand Command="ReadClients"/>`))
	if ansStream.Status != statusNACK || !strings.Contains(ansStream.Message, "stream controller not configured") {
		t.Fatalf("nil StreamController: got %+v", ansStream)
	}
	ansOrder := parseAnswer(t, hNil.HandleXML(t.Context(), `<HelperCommand Command="ReadOrders" Client="C" Stream="S"/>`))
	if ansOrder.Status != statusNACK || !strings.Contains(ansOrder.Message, "order controller not configured") {
		t.Fatalf("nil OrderController: got %+v", ansOrder)
	}

	// Panicking backend must be recovered cleanly into a NACK.
	panicBackend := &richStubBackend{panicOnCall: true}
	hPanic := NewHandler(panicBackend, panicBackend, slog.New(slog.DiscardHandler))
	for _, xmlReq := range []string{
		`<HelperCommand Command="ReadClients"/>`,
		`<HelperCommand Command="WriteOrderDirect" Client="C" Stream="S"><Order Command="DateTimeWrite"/></HelperCommand>`,
	} {
		ans := parseAnswer(t, hPanic.HandleXML(t.Context(), xmlReq))
		if ans.Status != statusNACK || ans.Message != "internal error" {
			t.Fatalf("expected recovered NACK for %q, got %+v", xmlReq, ans)
		}
	}
}

// TestIsCompleteHelperFrameXML10Conformity verifies XML 1.0 quote-aware '>'
// scanning inside attributes, tag-name boundary checks, and nested child handling.
func TestIsCompleteHelperFrameXML10Conformity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"xml-decl-only", `<?xml version="1.0"?>`, false},
		{"open-tag-only", `<HelperCommand Command="WriteOrderDirect">`, false},
		{"nested-self-closing-child", `<HelperCommand Command="WriteOrderDirect"><Order Command="DateTimeWrite"/>`, false},
		{"closed-with-child", `<HelperCommand Command="WriteOrderDirect"><Order Command="DateTimeWrite"/></HelperCommand>`, true},
		{"self-closing-single", `<HelperCommand Command="ReadClients"/>`, true},
		{"self-closing-multiline", "<HelperCommand Command=\"ReadClients\"\n  Client=\"EXAMPLE\"/>", true},
		{"self-closing-with-literal-gt-in-double-quotes", `<HelperCommand Command="SendDataRecord" GID="0" DID="0" Record="@@ >9"/>`, true},
		{"self-closing-with-literal-gt-in-single-quotes", `<HelperCommand Command='SendDataRecord' GID='0' DID='0' Record='@@ >9'/>`, true},
		{"open-tag-with-literal-gt-not-yet-closed", `<HelperCommand Command="SendDataRecord" Record="@@ >9">`, false},
		{"tag-name-prefix-collision", `<HelperCommandExtra Command="ReadClients"/>`, false},
		{"prefix-collision-in-comment-then-real-tag", "<!-- <HelperCommandExtra/> -->\n<HelperCommand Command=\"ReadClients\"/>", true},
		{"truncated-open-tag", `<HelperCommand`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isCompleteHelperFrame([]byte(tc.raw)); got != tc.want {
				t.Fatalf("isCompleteHelperFrame(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

// TestServerUTF16BEWithBOMAndOversizedNACK verifies UTF-16BE BOM stripping,
// pipelined multi-frame exchanges, XML 1.0 literal '>' in attributes over TCP,
// and oversized UTF-16BE frame rejection with XML header.
func TestServerUTF16BEWithBOMAndOversizedNACK(t *testing.T) {
	t.Parallel()
	b := &richStubBackend{clients: []string{"EXAMPLE"}, streams: []string{"STREAM01"}}
	srv := NewServer("127.0.0.1:0", b, b, slog.New(slog.DiscardHandler))
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	readUTF16Reply := func(t *testing.T, r *bufio.Reader) string {
		t.Helper()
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

	// 1. UTF-16BE with BOM + literal '>' inside attribute value + ISO-8859-1 declaration.
	conn1 := dialHelperServer(t, srv)
	r1 := bufio.NewReader(conn1)
	bomFrame := append([]byte{0xFE, 0xFF}, charset.EncodeUTF16BE(
		"<?xml version=\"1.0\" encoding=\"iso-8859-1\"?>\r\n"+
			"<HelperCommand Command=\"SendDataRecord\" Client=\"EXAMPLE\" Stream=\"STREAM01\" GID=\"0\" DID=\"0\" Record=\"@@ >9\"/>\r\n",
	)...)
	if _, err := conn1.Write(bomFrame); err != nil {
		t.Fatalf("Write BOM frame: %v", err)
	}
	ans1 := parseAnswer(t, strings.TrimSpace(readUTF16Reply(t, r1)))
	if ans1.Status != statusACK || b.lastRec != "@@ >9" {
		t.Fatalf("BOM + literal '>' frame failed: ans=%+v rec=%q", ans1, b.lastRec)
	}

	// 1b. Second pipelined frame on same connection carrying a repeated UTF-16BE BOM.
	bomFrame2 := append([]byte{0xFE, 0xFF}, charset.EncodeUTF16BE(
		"<HelperCommand Command=\"ReadClients\"/>\r\n",
	)...)
	if _, err := conn1.Write(bomFrame2); err != nil {
		t.Fatalf("Write second BOM frame: %v", err)
	}
	ans1b := parseAnswer(t, strings.TrimSpace(readUTF16Reply(t, r1)))
	if ans1b.Status != statusACK || len(ans1b.Clients) != 1 || ans1b.Clients[0].ClientName != "EXAMPLE" {
		t.Fatalf("second pipelined BOM frame failed: %+v", ans1b)
	}

	// 2. Oversized UTF-16BE single-line frame without '\n' must return NACK with xmlHeader.
	conn2 := dialHelperServer(t, srv)
	r2 := bufio.NewReader(conn2)
	hugeUTF16 := charset.EncodeUTF16BE("<" + strings.Repeat("A", maxFrameBytes+64))
	_, _ = conn2.Write(hugeUTF16)
	reply2 := strings.TrimSpace(readUTF16Reply(t, r2))
	ans2 := parseAnswer(t, reply2)
	if ans2.Status != statusNACK || !strings.Contains(ans2.Message, "frame too large") {
		t.Fatalf("expected UTF-16BE frame too large NACK, got %+v", ans2)
	}
}

// TestServerLifecycleAndConcurrencyLimits verifies Start/Stop idempotency,
// ErrServerStarted/ErrServerStopped guards, maxConcurrentConns rejection,
// and immediate unblocking of idle connections on Stop.
func TestServerLifecycleAndConcurrencyLimits(t *testing.T) {
	t.Parallel()
	b := &richStubBackend{clients: []string{"EXAMPLE"}}
	srv := NewServer("127.0.0.1:0", b, b, slog.New(slog.DiscardHandler))
	if srv.Addr() != nil {
		t.Fatalf("expected nil Addr before Start, got %v", srv.Addr())
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	srvAddr := srv.Addr()
	if srvAddr == nil {
		t.Fatal("Addr() returned nil after Start")
	}
	if err := srv.Start(t.Context()); !errors.Is(err, ErrServerStarted) {
		t.Fatalf("second Start = %v, want ErrServerStarted", err)
	}

	// Fill all maxConcurrentConns slots with idle connections.
	conns := make([]net.Conn, 0, maxConcurrentConns)
	for range maxConcurrentConns {
		c := dialHelperServer(t, srv)
		// Send partial frame so server accepts and occupies the semaphore slot.
		_, _ = c.Write([]byte("<?xml version=\"1.0\"?>\r\n"))
		conns = append(conns, c)
	}
	// Give acceptLoop a brief moment to acquire all slots, then verify overflow rejection.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		extra, err := net.Dial("tcp", srvAddr.String())
		if err == nil {
			_ = extra.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			var one [1]byte
			_, _ = extra.Read(one[:])
			_ = extra.Close()
		}
		if srv.rejectedConns.Load() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if srv.rejectedConns.Load() == 0 {
		t.Fatal("expected at least one connection rejected when maxConcurrentConns slots are occupied")
	}

	// Stop must unblock all idle connections promptly and be idempotent.
	stopDone := make(chan error, 1)
	go func() { stopDone <- srv.Stop() }()
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop blocked waiting on idle client connections")
	}
	if err := srv.Stop(); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if err := srv.Start(t.Context()); !errors.Is(err, ErrServerStopped) {
		t.Fatalf("Start after Stop = %v, want ErrServerStopped", err)
	}
	_ = conns
}

// TestHandleXMLTrailingSmugglingBOMCancelAndSingleLineNACK verifies:
//   - UTF-8 BOM (\uFEFF) prefix is accepted,
//   - Trailing XML elements/text after </HelperCommand> are rejected (no silent drop),
//   - Trailing XML comments and whitespace are permitted,
//   - Multi-line backend error messages are sanitized to single-line TCP responses so
//     persistent line-delimited connections never desynchronize,
//   - An already-canceled context short-circuits with NACK without invoking controllers,
//   - Whitespace-only SendDataRecord Record="   " is rejected, and
//   - A zero-value &Handler{} (nil logger/controllers) never panics.
func TestHandleXMLTrailingSmugglingBOMCancelAndSingleLineNACK(t *testing.T) {
	t.Parallel()

	// 1. UTF-8 BOM + trailing XML comment/whitespace accepted.
	b := &richStubBackend{clients: []string{"EXAMPLE"}}
	h := NewHandler(b, b, slog.New(slog.DiscardHandler))
	bomReq := "\uFEFF<?xml version=\"1.0\" encoding=\"utf-8\"?><HelperCommand Command=\"ReadClients\"/> <!-- ok --> \n"
	ans := parseAnswer(t, h.HandleXML(t.Context(), bomReq))
	if ans.Status != statusACK || len(ans.Clients) != 1 {
		t.Fatalf("UTF-8 BOM + comment failed: %+v", ans)
	}

	// 2. Concatenated commands / trailing text must be rejected with NACK.
	for _, smuggled := range []string{
		`<HelperCommand Command="ReadClients"/><HelperCommand Command="DeleteOrderFile" Client="C" Stream="S"/>`,
		`<HelperCommand Command="ReadClients"/>stray-text`,
	} {
		ans := parseAnswer(t, h.HandleXML(t.Context(), smuggled))
		if ans.Status != statusNACK {
			t.Fatalf("expected NACK for trailing XML %q, got %+v", smuggled, ans)
		}
	}

	// 3. Canceled context short-circuits before calling side-effecting controllers.
	panicIfCalled := &richStubBackend{panicOnCall: true}
	hCancel := NewHandler(panicIfCalled, panicIfCalled, slog.New(slog.DiscardHandler))
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	ansCancel := parseAnswer(t, hCancel.HandleXML(canceledCtx, `<HelperCommand Command="DeleteOrderFile" Client="C" Stream="S"/>`))
	if ansCancel.Status != statusNACK || !strings.Contains(ansCancel.Message, "request canceled") {
		t.Fatalf("expected canceled NACK without invoking backend, got %+v", ansCancel)
	}

	// 4. Whitespace-only Record attribute falls back to body or returns NACK if body is also empty.
	wsAns := parseAnswer(t, h.HandleXML(t.Context(), `<HelperCommand Command="SendDataRecord" Client="C" Stream="S" GID="0" DID="0" Record="   "/>`))
	if wsAns.Status != statusNACK || !strings.Contains(wsAns.Message, "empty data record") {
		t.Fatalf("expected NACK for whitespace-only Record, got %+v", wsAns)
	}

	// 5. Zero-value &Handler{} (nil logger + nil controllers) must never panic.
	var zeroHandler Handler
	zAns := parseAnswer(t, zeroHandler.HandleXML(t.Context(), `<HelperCommand`))
	if zAns.Status != statusNACK {
		t.Fatalf("zero-value Handler malformed XML: got %+v", zAns)
	}

	// 6. Multi-line backend error must never emit raw CR/LF inside <HelperAnswer>
	//    and must keep a persistent TCP connection synchronized for subsequent commands.
	multiErrBackend := &richStubBackend{
		clients: []string{"EXAMPLE"},
		err:     errors.New("first line\r\nsecond line\nthird line"),
	}
	srv := NewServer("127.0.0.1:0", multiErrBackend, multiErrBackend, slog.New(slog.DiscardHandler))
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	conn := dialHelperServer(t, srv)
	r := bufio.NewReader(conn)
	if _, err := conn.Write([]byte("<HelperCommand Command=\"DeleteOrderFile\" Client=\"C\" Stream=\"S\"/>\r\n")); err != nil {
		t.Fatalf("Write 1: %v", err)
	}
	line1, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("ReadString 1: %v", err)
	}
	trimmed1 := strings.TrimRight(line1, "\r\n")
	if strings.ContainsAny(trimmed1, "\r\n") {
		t.Fatalf("response contained embedded CR/LF: %q", trimmed1)
	}
	ans1 := parseAnswer(t, trimmed1)
	if ans1.Status != statusNACK || !strings.Contains(ans1.Message, "first line") || !strings.Contains(ans1.Message, "third line") {
		t.Fatalf("unexpected sanitized multi-line NACK: %+v", ans1)
	}

	// Next command on the same persistent TCP connection must stay perfectly framed.
	if _, err := conn.Write([]byte("<HelperCommand Command=\"ReadClients\"/>\r\n")); err != nil {
		t.Fatalf("Write 2: %v", err)
	}
	line2, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("ReadString 2: %v", err)
	}
	ans2 := parseAnswer(t, strings.TrimSpace(line2))
	if ans2.Status != statusACK || len(ans2.Clients) != 1 || ans2.Clients[0].ClientName != "EXAMPLE" {
		t.Fatalf("persistent connection desynchronized after multi-line NACK: %+v", ans2)
	}
}
