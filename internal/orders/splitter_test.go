package orders

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/otuschhoff/seki/internal/TermProto"
	"github.com/otuschhoff/seki/internal/config"
)

func TestSplitReader(t *testing.T) {
	t.Parallel()
	input := strings.Join([]string{
		"000-00",
		"@@ Y0000011300410FFFFFFFF00",
		"A@ Y0000011300410FFFFFFFF00",
		"@@ Y10000402",
		"CA >3p0100002359FF00007FFF",
		"",
	}, "\r\n")

	res, err := SplitReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("SplitReader error: %v", err)
	}
	if res.Skipped != 1 || !res.HasResetHeader {
		t.Fatalf("Skipped=%d HasResetHeader=%v, want 1 / true", res.Skipped, res.HasResetHeader)
	}
	if len(res.ByAddress["@@"]) != 2 {
		t.Fatalf("@@ count=%d, want 2", len(res.ByAddress["@@"]))
	}
	if len(res.ByAddress["A@"]) != 1 || len(res.ByAddress["CA"]) != 1 {
		t.Fatalf("unexpected split map: %#v", res.ByAddress)
	}
}

func encodeUTF16LEWithBOM(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, 2+len(u16)*2)
	out[0] = 0xFF
	out[1] = 0xFE
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(out[2+2*i:4+2*i], v)
	}
	return out
}

func TestSplitReaderUTF16LEAndAuditUTF16BE(t *testing.T) {
	t.Parallel()
	raw := encodeUTF16LEWithBOM("000-00\r\n@@ >9\r\n")
	res, err := SplitReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("SplitReader UTF-16 LE error: %v", err)
	}
	if !res.HasResetHeader {
		t.Fatal("expected HasResetHeader=true for PARA.rec")
	}
	if got := res.ByAddress["@@"]; len(got) != 1 || got[0] != "@@ >9" {
		t.Fatalf("unexpected UTF-16 LE records: %#v", got)
	}

	dir := t.TempDir()
	if err := WriteAuditFiles(dir, "parameterDown", res.ByAddress); err != nil {
		t.Fatalf("WriteAuditFiles: %v", err)
	}
	auditPath := filepath.Join(dir, "terminal0000.parameterDown")
	auditBytes, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit file: %v", err)
	}
	if len(auditBytes) < 2 || auditBytes[0] != 0xFE || auditBytes[1] != 0xFF {
		t.Fatalf("expected UTF-16 BE BOM (FE FF), got %x", auditBytes[:min(4, len(auditBytes))])
	}
	roundTrip, err := SplitFile(auditPath)
	if err != nil {
		t.Fatalf("SplitFile on UTF-16 BE audit file: %v", err)
	}
	if got := roundTrip.ByAddress["@@"]; len(got) != 1 || got[0] != "@@ >9" {
		t.Fatalf("audit round-trip mismatch: %#v", got)
	}
}

type fakeSender struct {
	mu     sync.Mutex
	addrs  []string
	status uint16
	sent   []string
}

func (f *fakeSender) Addresses() []string { return f.addrs }
func (f *fakeSender) ControllerKey(addr string) string {
	if len(addr) >= 1 {
		return addr[:1] // group same GID onto one controller
	}
	return addr
}
func (f *fakeSender) Health() []TermProto.TerminalHealth {
	return nil
}
func (f *fakeSender) SendRecord(_ context.Context, _ string, record string) (uint16, string, error) {
	f.mu.Lock()
	f.sent = append(f.sent, record)
	st := f.status
	f.mu.Unlock()
	return st, "", nil
}
func (f *fakeSender) SendToGIDDID(ctx context.Context, gid, did int, record string) (uint16, string, error) {
	addr, err := TermProto.FormatAddress(gid, did)
	if err != nil {
		return 0, "", err
	}
	return f.SendRecord(ctx, addr, record)
}

func waitOrderDone(t *testing.T, mgr *Manager, id string) Order {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if o, ok := mgr.ReadOrderStatus("EXAMPLE", "STREAM01", id); ok && (o.State == StateFinishedOK || o.State == StateFinishedError) {
			return o
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("order %s did not finish in time", id)
	return Order{}
}

func TestManagerLiveProtocolOrders(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{
		ClientName: "EXAMPLE",
		StreamName: "STREAM01",
		DataDir:    tmpDir,
		StagingDir: tmpDir,
	}
	store, err := NewStore(filepath.Join(tmpDir, "orders.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sender := &fakeSender{
		addrs:  []string{"@@", "@A"},
		status: TermProto.AckStatusOK, // 0x0003 real hardware ACK
	}
	mgr := NewManager(cfg, store, sender, logger)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Stop()

	// 1. DateTimeWrite (fileless) -> <addr> U1YYMMDDHHMMSS for @@ and @A.
	o1, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: -1, DID: -1})
	if err != nil {
		t.Fatalf("SubmitOrder DateTimeWrite: %v", err)
	}
	if got := waitOrderDone(t, mgr, o1.ID); got.State != StateFinishedOK || got.RecordsSent != 2 {
		t.Fatalf("DateTimeWrite got %+v", got)
	}

	// 2. DaylightSavingTime (fileless) -> <addr> T8 for @@ and @A.
	o2, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DaylightSavingTime", GID: -1, DID: -1})
	if err != nil {
		t.Fatalf("SubmitOrder DaylightSavingTime: %v", err)
	}
	if got := waitOrderDone(t, mgr, o2.ID); got.State != StateFinishedOK || got.RecordsSent != 2 {
		t.Fatalf("DaylightSavingTime got %+v", got)
	}

	// 3. TransparentDataDownload with UTF-16 LE PARA.rec -> -00 and >9 broadcast to @@ and @A.
	paraPath := filepath.Join(tmpDir, "PARA.rec")
	if err := os.WriteFile(paraPath, encodeUTF16LEWithBOM("000-00\r\n@@ >9\r\n"), 0o640); err != nil {
		t.Fatalf("write PARA.rec: %v", err)
	}
	o3, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "TransparentDataDownload", File: paraPath, GID: -1, DID: -1})
	if err != nil {
		t.Fatalf("SubmitOrder TransparentDataDownload: %v", err)
	}
	if got := waitOrderDone(t, mgr, o3.ID); got.State != StateFinishedOK || got.RecordsSent != 4 {
		t.Fatalf("TransparentDataDownload got %+v", got)
	}

	// 4. Unconfigured ParameterDownload (GID=4, DID=2, missing ZUTRITT.1026) -> FinishedOK, 0 sent.
	o4, err := mgr.SubmitOrder(ctx, OrderRequest{
		OrderType: "ParameterDownload",
		File:      filepath.Join(tmpDir, "ZUTRITT.1026"),
		GID:       4,
		DID:       2,
	})
	if err != nil {
		t.Fatalf("SubmitOrder unconfigured ParameterDownload: %v", err)
	}
	if got := waitOrderDone(t, mgr, o4.ID); got.State != StateFinishedOK || got.RecordsSent != 0 {
		t.Fatalf("unconfigured ParameterDownload got %+v", got)
	}

	// 5. Real hardware NACK (0x0004) -> FinishedError.
	sender.mu.Lock()
	sender.status = TermProto.AckStatusNACK
	sender.mu.Unlock()
	o5, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DaylightSavingTime", GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder NACK test: %v", err)
	}
	if got := waitOrderDone(t, mgr, o5.ID); got.State != StateFinishedError {
		t.Fatalf("expected FinishedError on AckStatusNACK (0x0004), got %+v", got)
	}

	// 6. Symlink inside StagingDir pointing outside must be blocked by os.OpenRoot.
	outsideFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("@@ >9\r\n"), 0o600); err != nil {
		t.Fatalf("write outsideFile: %v", err)
	}
	symlinkPath := filepath.Join(tmpDir, "escape.rec")
	if err := os.Symlink(outsideFile, symlinkPath); err == nil {
		sender.mu.Lock()
		sender.status = TermProto.AckStatusOK
		sender.mu.Unlock()
		o6, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "MasterRecordDownload", File: symlinkPath, GID: -1, DID: -1})
		if err != nil {
			t.Fatalf("SubmitOrder symlink: %v", err)
		}
		if got := waitOrderDone(t, mgr, o6.ID); got.State != StateFinishedError {
			t.Fatalf("expected FinishedError for symlink escaping staging_dir, got %+v", got)
		}
	}
}
