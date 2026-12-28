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

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/termproto"
)

type fakeSender struct {
	mu          sync.Mutex
	addrs       []string
	dstExtended map[string]bool
	status      uint16
	nackMatch   string
	sent        []string
}

func (f *fakeSender) Addresses() []string { return f.addrs }
func (f *fakeSender) ControllerKey(addr string) string {
	if len(addr) >= 1 {
		return addr[:1] // group same GID onto one controller
	}
	return addr
}

func (f *fakeSender) IsDSTExtended(addr string) bool {
	if f.dstExtended != nil {
		if v, ok := f.dstExtended[addr]; ok {
			return v
		}
	}
	return true
}

func (f *fakeSender) Health() []termproto.TerminalHealth {
	return nil
}

func (f *fakeSender) SendRecord(_ context.Context, _ string, record string) (uint16, string, error) {
	f.mu.Lock()
	f.sent = append(f.sent, record)
	st := f.status
	if f.nackMatch != "" && strings.Contains(record, f.nackMatch) {
		st = termproto.AckStatusNACK
	}
	f.mu.Unlock()
	return st, "", nil
}

func (f *fakeSender) SendToGIDDID(ctx context.Context, gid, did int, record string) (uint16, string, error) {
	addr, err := termproto.FormatAddress(gid, did)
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
		status: termproto.AckStatusOK, // 0x0003 real hardware ACK
	}
	mgr := NewManager(cfg, store, sender, logger)
	ctx := t.Context()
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

	// 2. DaylightSavingTime (fileless) -> 4 records for legacy [660] (T8, >8E01, >3E01..., >9)
	//    + 3 records for extended [666]/[751] (T8, >3E01..., >9) = 7 records total.
	sender.mu.Lock()
	sender.sent = nil
	sender.dstExtended = map[string]bool{"@@": false, "@A": true}
	sender.mu.Unlock()
	o2, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DaylightSavingTime", GID: -1, DID: -1})
	if err != nil {
		t.Fatalf("SubmitOrder DaylightSavingTime: %v", err)
	}
	if len(o2.ID) != 23 || !strings.HasPrefix(o2.ID, "ORDER_") {
		t.Fatalf("order ID %q must be strictly 23 chars for LegacyBridge compatibility (got len=%d)", o2.ID, len(o2.ID))
	}
	if got := waitOrderDone(t, mgr, o2.ID); got.State != StateFinishedOK || got.RecordsSent != 7 {
		t.Fatalf("DaylightSavingTime got %+v (want 7 records)", got)
	}
	sender.mu.Lock()
	dstSent := append([]string(nil), sender.sent...)
	sender.mu.Unlock()
	if len(dstSent) != 7 || dstSent[0] != "@@ T8" || dstSent[1] != "@@ >8E01" || !strings.HasPrefix(dstSent[2], "@@ >3E01") || len(dstSent[2]) != 14 || dstSent[3] != "@@ >9" ||
		dstSent[4] != "@A T8" || !strings.HasPrefix(dstSent[5], "@A >3E01") || len(dstSent[5]) != 23 || dstSent[6] != "@A >9" {
		t.Fatalf("unexpected DST wire sequence: %#v", dstSent)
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

	// 5. ParameterDownload NACK (0x0004) on mid-file >3lk record MUST still send trailing "@@ >9"
	// commit while marking the order FinishedError (matching capture.pcapng seq=15967..15968).
	sender.mu.Lock()
	sender.sent = nil
	sender.status = termproto.AckStatusOK
	sender.nackMatch = ">3lk4"
	sender.mu.Unlock()
	zutritt0 := encodeUTF16LEWithBOM("000-00\r\n@@ >3p0100002359\r\n@@ >3lk404000000000000Nebentuer\r\n@@ >9\r\n")
	o5, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "ParameterDownload", File: "ZUTRITT.0", Data: zutritt0, GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder ParameterDownload NACK test: %v", err)
	}
	got5 := waitOrderDone(t, mgr, o5.ID)
	if got5.State != StateFinishedError || got5.RecordsSent != 2 {
		t.Fatalf("expected FinishedError with 2/3 ACKed records (including trailing >9), got %+v", got5)
	}
	sender.mu.Lock()
	pSent := append([]string(nil), sender.sent...)
	sender.nackMatch = ""
	sender.mu.Unlock()
	if len(pSent) != 3 || pSent[2] != "@@ >9" {
		t.Fatalf("expected trailing '@@ >9' commit after mid-batch NACK, got %#v", pSent)
	}

	// 6. Stream-wide MasterRecordDownload appends "<subAddr> Y9" for sub-terminals (@A).
	sender.mu.Lock()
	sender.sent = nil
	sender.mu.Unlock()
	sendRec := []byte("@@ Y0000011300410FFF\r\n@@ Y9\r\n")
	oMaster, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "MasterRecordDownload", File: "SEND.REC", Data: sendRec, GID: -1, DID: -1})
	if err != nil {
		t.Fatalf("SubmitOrder MasterRecordDownload: %v", err)
	}
	if got := waitOrderDone(t, mgr, oMaster.ID); got.State != StateFinishedOK || got.RecordsSent != 3 {
		t.Fatalf("MasterRecordDownload got %+v (want 3 records including @A Y9)", got)
	}
	sender.mu.Lock()
	mSent := append([]string(nil), sender.sent...)
	sender.mu.Unlock()
	if len(mSent) != 3 || mSent[0] != "@@ Y0000011300410FFF" || mSent[1] != "@@ Y9" || mSent[2] != "@A Y9" {
		t.Fatalf("unexpected MasterRecordDownload wire sequence: %#v", mSent)
	}

	// 7. Symlink inside StagingDir pointing outside must be blocked by os.OpenRoot.
	outsideFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("@@ >9\r\n"), 0o600); err != nil {
		t.Fatalf("write outsideFile: %v", err)
	}
	symlinkPath := filepath.Join(tmpDir, "escape.rec")
	if err := os.Symlink(outsideFile, symlinkPath); err == nil {
		sender.mu.Lock()
		sender.status = termproto.AckStatusOK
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

func TestManagerStartStopConcurrencyAndIdempotency(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.StagingDir = tmpDir
	cfg.BackupTime = "03:00"
	store, err := NewStore(filepath.Join(tmpDir, "orders.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	mgr := NewManager(cfg, store, &fakeSender{addrs: []string{"@@"}}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { mgr.Start(t.Context()) })
		wg.Go(func() { mgr.Stop() })
	}
	wg.Wait()
	mgr.Start(t.Context()) // no-op after Stop
	mgr.Stop()
}
