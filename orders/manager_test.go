package orders

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/config"
)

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
	if len(o2.ID) != 23 || !strings.HasPrefix(o2.ID, "ORDER_") {
		t.Fatalf("order ID %q must be strictly 23 chars for LegacyBridge compatibility (got len=%d)", o2.ID, len(o2.ID))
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
