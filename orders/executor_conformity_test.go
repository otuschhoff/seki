package orders

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/termproto"
)

// flexSender is a configurable RecordSender for testing panics, timeouts,
// dynamic DST detection, wildcard targeting, and NACK storms.
type flexSender struct {
	mu          sync.Mutex
	addrs       []string
	dstExtended map[string]bool
	onSend      func(ctx context.Context, addr, rec string) (uint16, string, error)
	sent        []string
}

func (f *flexSender) Addresses() []string { return f.addrs }

func (f *flexSender) ControllerKey(addr string) string {
	if len(addr) >= 1 {
		return addr[:1]
	}
	return addr
}

func (f *flexSender) IsDSTExtended(addr string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dstExtended != nil {
		if v, ok := f.dstExtended[addr]; ok {
			return v
		}
	}
	return true
}

func (f *flexSender) Health() []termproto.TerminalHealth { return nil }

func (f *flexSender) SendRecord(ctx context.Context, addr, record string) (uint16, string, error) {
	f.mu.Lock()
	f.sent = append(f.sent, record)
	cb := f.onSend
	f.mu.Unlock()
	if cb != nil {
		return cb(ctx, addr, record)
	}
	return termproto.AckStatusOK, "", nil
}

func (f *flexSender) SendToGIDDID(ctx context.Context, gid, did int, record string) (uint16, string, error) {
	addr, err := termproto.FormatAddress(gid, did)
	if err != nil {
		return 0, "", err
	}
	return f.SendRecord(ctx, addr, record)
}

func (f *flexSender) sentRecords() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

func newTestManager(t *testing.T, sender RecordSender) (*Manager, string) {
	t.Helper()
	tmpDir := t.TempDir()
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
	mgr := NewManager(cfg, store, sender, slog.New(slog.DiscardHandler))
	return mgr, tmpDir
}

// TestWriteAuditFilesContainedSecurity verifies that client/suffix path
// traversals and symlinks escaping DataDir are strictly rejected by os.OpenRoot.
func TestWriteAuditFilesContainedSecurity(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	byAddr := map[string][]string{"@@": {"@@ >9"}}

	for _, badClient := range []string{"", ".", "..", "../escape", "a/b", `a\b`, "C:evil"} {
		if err := writeAuditFilesContained(dataDir, badClient, auditSuffixParameter, byAddr); err == nil {
			t.Errorf("expected error for invalid audit client %q, got nil", badClient)
		}
	}
	for _, badSuffix := range []string{"", ".", "..", "../escape", "a/b"} {
		if err := writeAuditFilesContained(dataDir, "EXAMPLE", badSuffix, byAddr); err == nil {
			t.Errorf("expected error for invalid audit suffix %q, got nil", badSuffix)
		}
	}

	// Symlink at <dataDir>/ESCAPED pointing outside dataDir must be blocked by os.OpenRoot.
	outsideDir := t.TempDir()
	if err := os.Symlink(outsideDir, filepath.Join(dataDir, "ESCAPED")); err == nil {
		if err := writeAuditFilesContained(dataDir, "ESCAPED", auditSuffixParameter, byAddr); err == nil {
			t.Fatal("expected os.OpenRoot to block symlink escaping dataDir")
		}
		if entries, _ := os.ReadDir(outsideDir); len(entries) != 0 {
			t.Fatalf("outsideDir must remain untouched, found %d entries", len(entries))
		}
	}

	// Valid single-segment client and suffix must succeed with UTF-16 BE BOM output.
	if err := writeAuditFilesContained(dataDir, "EXAMPLE", auditSuffixParameter, byAddr); err != nil {
		t.Fatalf("valid writeAuditFilesContained failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "EXAMPLE", auditSuffixParameter, "terminal0000.parameterDown"))
	if err != nil {
		t.Fatalf("read audit output: %v", err)
	}
	if len(raw) < 2 || raw[0] != 0xFE || raw[1] != 0xFF {
		t.Fatalf("expected UTF-16 BE BOM (FE FF), got %x", raw[:min(4, len(raw))])
	}
}

// TestTargetAddressesWildcardFiltering verifies all four (GID, DID) filter
// combinations so partial wildcards never leak commands to unrelated controllers.
func TestTargetAddressesWildcardFiltering(t *testing.T) {
	t.Parallel()
	sender := &flexSender{addrs: []string{"@@", "@A", "A@", "CA"}}
	mgr, _ := newTestManager(t, sender)
	ctx := t.Context()
	mgr.Start(ctx)
	defer mgr.Stop()

	// 1. GID=0, DID=-1 -> only @@ and @A (never A@ or CA).
	o1, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: 0, DID: -1})
	if err != nil {
		t.Fatalf("SubmitOrder GID=0 DID=-1: %v", err)
	}
	if got := waitOrderDone(t, mgr, o1.ID); got.State != StateFinishedOK || got.RecordsSent != 2 {
		t.Fatalf("GID=0 DID=-1 got %+v (want 2 records)", got)
	}
	for _, rec := range sender.sentRecords() {
		if !strings.HasPrefix(rec, "@@ ") && !strings.HasPrefix(rec, "@A ") {
			t.Fatalf("GID=0 DID=-1 leaked command to unrelated address: %q", rec)
		}
	}

	// 2. GID=-1, DID=0 -> only @@ and A@ (never @A or CA).
	sender.mu.Lock()
	sender.sent = nil
	sender.mu.Unlock()
	o2, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: -1, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder GID=-1 DID=0: %v", err)
	}
	if got := waitOrderDone(t, mgr, o2.ID); got.State != StateFinishedOK || got.RecordsSent != 2 {
		t.Fatalf("GID=-1 DID=0 got %+v (want 2 records)", got)
	}
	for _, rec := range sender.sentRecords() {
		if !strings.HasPrefix(rec, "@@ ") && !strings.HasPrefix(rec, "A@ ") {
			t.Fatalf("GID=-1 DID=0 leaked command to unrelated address: %q", rec)
		}
	}

	// 3. Unconfigured GID=5, DID=-1 on a missing staging file -> FinishedOK, 0 sent.
	o3, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "ParameterDownload", File: "ZUTRITT.1280", GID: 5, DID: -1})
	if err != nil {
		t.Fatalf("SubmitOrder unconfigured GID=5: %v", err)
	}
	if got := waitOrderDone(t, mgr, o3.ID); got.State != StateFinishedOK || got.RecordsSent != 0 {
		t.Fatalf("unconfigured GID=5 got %+v", got)
	}

	// 4. Out-of-range GID=64 -> FinishedError with ErrInvalidAddress.
	o4, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: 64, DID: -1})
	if err != nil {
		t.Fatalf("SubmitOrder out-of-range GID=64: %v", err)
	}
	if got := waitOrderDone(t, mgr, o4.ID); got.State != StateFinishedError || !strings.Contains(got.ErrorMessage, "out of range") {
		t.Fatalf("expected FinishedError for GID=64, got %+v", got)
	}

	// 5. Partial wildcard on file order (GID=1, DID=-1) filters multi-controller SEND.REC to GID=1 only.
	sender.mu.Lock()
	sender.sent = nil
	sender.mu.Unlock()
	multiFile := []byte("@@ Y0000011300410\r\nA@ Y0000011300410\r\nCA Y0000011301400\r\n")
	o5, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "MasterRecordDownload", File: "SEND.REC", Data: multiFile, GID: 1, DID: -1})
	if err != nil {
		t.Fatalf("SubmitOrder filtered SEND.REC: %v", err)
	}
	if got := waitOrderDone(t, mgr, o5.ID); got.State != StateFinishedOK || got.RecordsSent != 1 {
		t.Fatalf("filtered SEND.REC got %+v (want 1 record for A@)", got)
	}
	if recs := sender.sentRecords(); len(recs) != 1 || recs[0] != "A@ Y0000011300410" {
		t.Fatalf("unexpected filtered SEND.REC records: %#v", recs)
	}
}

// TestExplicitMasterOrderTypeClassification verifies that TransparentDataDownload
// or custom order types do not accidentally trigger MasterRecordDownload Y9
// sub-terminal fan-out even when the file label is "SEND.REC".
func TestExplicitMasterOrderTypeClassification(t *testing.T) {
	t.Parallel()
	sender := &flexSender{addrs: []string{"@@", "@A"}}
	mgr, dataDir := newTestManager(t, sender)
	ctx := t.Context()
	mgr.Start(ctx)
	defer mgr.Stop()

	payload := []byte("@@ >9\r\n")
	o, err := mgr.SubmitOrder(ctx, OrderRequest{
		OrderType: "CustomMasterCheck",
		File:      "SEND.REC",
		Data:      payload,
		GID:       -1,
		DID:       -1,
	})
	if err != nil {
		t.Fatalf("SubmitOrder: %v", err)
	}
	if got := waitOrderDone(t, mgr, o.ID); got.State != StateFinishedOK || got.RecordsSent != 1 {
		t.Fatalf("unexpected order result: %+v", got)
	}
	for _, rec := range sender.sentRecords() {
		if strings.Contains(rec, "Y9") {
			t.Fatalf("non-MasterRecordDownload order must not fan out Y9 commit: %q", rec)
		}
	}
	if _, err := os.Stat(filepath.Join(dataDir, "EXAMPLE", auditSuffixParameter, "terminal0000.parameterDown")); err != nil {
		t.Fatalf("expected audit file under parameterDown, got err: %v", err)
	}
}

// TestCappedNACKErrorReporting verifies that a NACK storm (25 consecutive
// 0x0004 responses) still delivers the trailing ">9" commit while capping
// retained sample errors to maxBatchSampleErrors + 1 suppression summary.
func TestCappedNACKErrorReporting(t *testing.T) {
	t.Parallel()
	sender := &flexSender{
		addrs: []string{"@@"},
		onSend: func(_ context.Context, _, rec string) (uint16, string, error) {
			if strings.Contains(rec, ">3lk") {
				return termproto.AckStatusNACK, "", nil
			}
			return termproto.AckStatusOK, "", nil
		},
	}
	mgr, _ := newTestManager(t, sender)
	ctx := t.Context()
	mgr.Start(ctx)
	defer mgr.Stop()

	var b bytes.Buffer
	b.WriteString("000-00\r\n")
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&b, "@@ >3lk%02d000000000000Label\r\n", i)
	}
	b.WriteString("@@ >9\r\n")

	o, err := mgr.SubmitOrder(ctx, OrderRequest{
		OrderType: "ParameterDownload",
		File:      "ZUTRITT.0",
		Data:      b.Bytes(),
		GID:       0,
		DID:       0,
	})
	if err != nil {
		t.Fatalf("SubmitOrder: %v", err)
	}
	got := waitOrderDone(t, mgr, o.ID)
	if got.State != StateFinishedError || got.RecordsSent != 1 || got.RecordsTotal != 26 {
		t.Fatalf("unexpected NACK storm result: %+v", got)
	}
	if !strings.Contains(got.ErrorMessage, "and 20 additional record error(s) suppressed") {
		t.Fatalf("expected 20 suppressed errors summary, got: %q", got.ErrorMessage)
	}
	recs := sender.sentRecords()
	if len(recs) != 26 || recs[len(recs)-1] != "@@ >9" {
		t.Fatalf("expected trailing '@@ >9' after 25 NACKs, got %d recs ending with %q", len(recs), recs[len(recs)-1])
	}
}

// TestDynamicDSTRecordsTotalAfterT8 verifies that if IsDSTExtended transitions
// from true to false upon sending T8 (e.g. cold-start SV1 discovery), the
// worker sends the 4-step legacy sequence and records RecordsTotal == 4.
func TestDynamicDSTRecordsTotalAfterT8(t *testing.T) {
	t.Parallel()
	var sender *flexSender
	sender = &flexSender{
		addrs:       []string{"@@"},
		dstExtended: map[string]bool{"@@": true}, // cold start before T8
		onSend: func(_ context.Context, addr, rec string) (uint16, string, error) {
			if strings.HasSuffix(rec, termproto.ProgramNumberReadCmd) {
				sender.mu.Lock()
				sender.dstExtended[addr] = false // SV1 revealed legacy [660]
				sender.mu.Unlock()
			}
			return termproto.AckStatusOK, "", nil
		},
	}
	mgr, _ := newTestManager(t, sender)
	ctx := t.Context()
	mgr.Start(ctx)
	defer mgr.Stop()

	o, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DaylightSavingTime", GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder DST: %v", err)
	}
	got := waitOrderDone(t, mgr, o.ID)
	if got.State != StateFinishedOK || got.RecordsSent != termproto.DSTStepsLegacy || got.RecordsTotal != termproto.DSTStepsLegacy {
		t.Fatalf("expected 4/4 legacy DST records after dynamic T8 flip, got %+v", got)
	}
	recs := sender.sentRecords()
	if len(recs) != 4 || recs[0] != "@@ T8" || recs[1] != "@@ >8E01" || !strings.HasPrefix(recs[2], "@@ >3E01") || len(recs[2]) != 14 || recs[3] != "@@ >9" {
		t.Fatalf("unexpected dynamic DST wire sequence: %#v", recs)
	}
}

// TestWorkerSurvivesPanicAndTimeout verifies that neither a panicking sender
// nor a hung controller timing out kills the order worker goroutine.
func TestWorkerSurvivesPanicAndTimeout(t *testing.T) {
	t.Parallel()
	var mode atomic.Int32 // 1=panic, 2=hang, 0=ok
	sender := &flexSender{
		addrs: []string{"@@"},
		onSend: func(ctx context.Context, _, _ string) (uint16, string, error) {
			switch mode.Load() {
			case 1:
				panic("simulated sender crash")
			case 2:
				<-ctx.Done()
				return 0, "", ctx.Err()
			default:
				return termproto.AckStatusOK, "", nil
			}
		},
	}
	mgr, _ := newTestManager(t, sender)
	// Use a generous timeout for the panic and recovery steps so Windows CI
	// scheduler pauses cannot expire the context before the injected panic runs;
	// tighten the timeout specifically for the hang step below.
	mgr.SetOrderTimeout(2 * time.Second)
	ctx := t.Context()
	mgr.Start(ctx)
	defer mgr.Stop()

	// 1. Panicking order fails cleanly without killing worker.
	mode.Store(1)
	oPanic, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder panic: %v", err)
	}
	if got := waitOrderDone(t, mgr, oPanic.ID); got.State != StateFinishedError || !strings.Contains(got.ErrorMessage, "panic") {
		t.Fatalf("expected FinishedError with panic details, got %+v", got)
	}

	// 2. Hung order hits per-order timeout and finishes FinishedError.
	mgr.SetOrderTimeout(100 * time.Millisecond)
	mode.Store(2)
	oHang, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder hang: %v", err)
	}
	if got := waitOrderDone(t, mgr, oHang.ID); got.State != StateFinishedError || !strings.Contains(got.ErrorMessage, context.DeadlineExceeded.Error()) {
		t.Fatalf("expected deadline exceeded error, got %+v", got)
	}

	// 3. Subsequent healthy order still executes and succeeds.
	mgr.SetOrderTimeout(2 * time.Second)
	mode.Store(0)
	oOK, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder recovery: %v", err)
	}
	if got := waitOrderDone(t, mgr, oOK.ID); got.State != StateFinishedOK || got.RecordsSent != 1 {
		t.Fatalf("worker did not recover after panic/timeout: %+v", got)
	}
}

// TestPendingFilelessSyncCoalescing verifies that redundant pending
// DateTimeWrite / DaylightSavingTime orders coalesce onto the queued pending
// order, while distinct targets and file-bearing orders are never coalesced.
func TestPendingFilelessSyncCoalescing(t *testing.T) {
	t.Parallel()
	gate := make(chan struct{})
	var dtCalls atomic.Int32
	sender := &flexSender{
		addrs: []string{"@@", "A@"},
		onSend: func(_ context.Context, _, rec string) (uint16, string, error) {
			if strings.Contains(rec, "BLOCK") {
				<-gate
			}
			if strings.Contains(rec, " U1") {
				dtCalls.Add(1)
			}
			return termproto.AckStatusOK, "", nil
		},
	}
	mgr, _ := newTestManager(t, sender)
	ctx := t.Context()
	mgr.Start(ctx)
	defer mgr.Stop()

	// Block the single worker with a file order so subsequent orders stay StatePending.
	oBlock, err := mgr.SubmitOrder(ctx, OrderRequest{
		OrderType: "ParameterDownload",
		File:      "BLOCK.rec",
		Data:      []byte("@@ BLOCK\r\n"),
		GID:       0,
		DID:       0,
	})
	if err != nil {
		t.Fatalf("SubmitOrder block: %v", err)
	}

	// Wait until oBlock enters StateRunning so the worker is occupied.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cur, ok := mgr.ReadOrderStatus("EXAMPLE", "STREAM01", oBlock.ID); ok && cur.State == StateRunning {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Submit 3 identical DateTimeWrite orders -> must coalesce to 1 order ID.
	oDT1, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder DT1: %v", err)
	}
	oDT2, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder DT2: %v", err)
	}
	oDT3, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder DT3: %v", err)
	}
	if oDT1.ID != oDT2.ID || oDT1.ID != oDT3.ID {
		t.Fatalf("expected identical pending DateTimeWrite orders to coalesce: got %q, %q, %q", oDT1.ID, oDT2.ID, oDT3.ID)
	}

	// Different target (GID=1) must NOT coalesce.
	oDTOther, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "DateTimeWrite", GID: 1, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder DTOther: %v", err)
	}
	if oDTOther.ID == oDT1.ID {
		t.Fatal("DateTimeWrite for different GID must not coalesce")
	}

	// File-bearing orders must NEVER coalesce.
	oFile1, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "MasterRecordDownload", File: "SEND.REC", Data: []byte("@@ Y9\r\n"), GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder file1: %v", err)
	}
	oFile2, err := mgr.SubmitOrder(ctx, OrderRequest{OrderType: "MasterRecordDownload", File: "SEND.REC", Data: []byte("@@ Y9\r\n"), GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder file2: %v", err)
	}
	if oFile1.ID == oFile2.ID {
		t.Fatal("file-bearing MasterRecordDownload orders must never coalesce")
	}

	// Unblock worker and verify all orders complete cleanly with exactly 2 U1 calls (1 for GID=0, 1 for GID=1).
	close(gate)
	for _, id := range []string{oBlock.ID, oDT1.ID, oDTOther.ID, oFile1.ID, oFile2.ID} {
		if got := waitOrderDone(t, mgr, id); got.State != StateFinishedOK {
			t.Fatalf("order %s failed: %+v", id, got)
		}
	}
	if got := dtCalls.Load(); got != 2 {
		t.Fatalf("expected 2 U1 terminal calls (coalesced GID=0 + GID=1), got %d", got)
	}
}

// TestSplitBytesParityAndSizeCap verifies SplitBytes produces identical output
// to SplitReader and rejects payloads exceeding maxStagingFileSz.
func TestSplitBytesParityAndSizeCap(t *testing.T) {
	t.Parallel()
	payload := encodeUTF16LEWithBOM("000-00\r\n@@ Y00000113\r\nXX\r\n!! bad\r\nA@ >9\r\n")
	resBytes, err := SplitBytes(payload)
	if err != nil {
		t.Fatalf("SplitBytes: %v", err)
	}
	resReader, err := SplitReader(bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("SplitReader: %v", err)
	}
	aaLines := resBytes.ByAddress["@@"]
	aAtLines := resBytes.ByAddress["A@"]
	if resBytes.HasResetHeader != resReader.HasResetHeader || resBytes.Skipped != resReader.Skipped ||
		len(resBytes.ByAddress) != len(resReader.ByAddress) ||
		len(aaLines) != 1 || aaLines[0] != "@@ Y00000113" ||
		len(aAtLines) != 1 || aAtLines[0] != "A@ >9" {
		t.Fatalf("SplitBytes vs SplitReader mismatch: bytes=%+v reader=%+v", resBytes, resReader)
	}
	if resBytes.Skipped != 3 { // 000-00 + "XX" (<3 bytes) + "!! bad" (invalid address)
		t.Fatalf("expected 3 skipped lines, got %d", resBytes.Skipped)
	}

	// Verify oversized payload rejection without allocating 32 MiB+ if not needed;
	// allocate exact boundary + 1 byte to confirm cap enforcement.
	oversized := make([]byte, maxStagingFileSz+1)
	if _, err := SplitBytes(oversized); err == nil || !errors.Is(err, err) || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected size limit error from SplitBytes, got %v", err)
	}
}
