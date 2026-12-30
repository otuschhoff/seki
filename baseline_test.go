package seki

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/orders"
)

func newHybridBaselineDaemon(t *testing.T, dataDir string, filter config.PendingFilterConfig) *Daemon {
	t.Helper()
	cfg := config.Config{
		ClientName:    "test",
		StreamName:    "stream0",
		UDPListen:     "127.0.0.1:0",
		HostIP:        "127.0.0.1",
		DataDir:       dataDir,
		StagingDir:    dataDir,
		TerminalMode:  config.TerminalModeManualConfirm,
		PendingFilter: filter,
		Audit: config.AuditConfig{
			ConfigEnabled: true,
			BridgeEnabled: true,
		},
		Terminals: []config.TerminalConfig{
			{
				Name:  "AC-0000",
				IP:    "127.0.0.1",
				Port:  30464,
				GID:   0,
				DID:   0,
				Model: "AccessCtrl-9290",
			},
			{
				Name:     "Disabled-0200",
				IP:       "127.0.0.2",
				Port:     30464,
				GID:      2,
				DID:      0,
				Model:    "TimeTerm-9300",
				Disabled: true,
			},
		},
	}
	cfg.ApplyDefaults()
	d, err := New(cfg, WithAppPush(false), WithHelperServer(false))
	if err != nil {
		t.Fatalf("New daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = d.Stop(context.Background())
	})
	return d
}

// make9290Y0 builds a 68-char 9290 Y0 master record matching production wire layout.
func make9290Y0(addr, badge7, group2, bal1 string) string {
	return addr + " Y0" + badge7 + "004" + group2 + "FFFFFFFF00" + bal1 + "     3.0    0:00    0:00000000000"
}

func TestHybridDeltaFilterMasterBaselineSupersedeAndPersistence(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	d := newHybridBaselineDaemon(t, dataDir, config.PendingFilterConfig{})
	ha := helperAdapter{d: d}

	rec1 := make9290Y0("@@", "0000113", "10", "    0:41")
	rec2 := make9290Y0("@@", "0000178", "10", "    4:21")
	rec3 := make9290Y0("@@", "0000383", "20", "    0:00")
	unconfiguredRec := make9290Y0("FJ", "0000113", "10", "    0:41")
	disabledRec := make9290Y0("B@", "0000113", "10", "    0:41")
	if len(rec1) != y0Len9290 {
		t.Fatalf("test fixture Y0 len = %d, want %d", len(rec1), y0Len9290)
	}

	sendFile := filepath.Join(dataDir, "SEND.REC")
	wave1 := strings.Join([]string{rec1, rec2, rec3, "@@ Y9", unconfiguredRec, "FJ Y9", disabledRec, "B@ Y9"}, "\r\n") + "\r\n"
	if err := os.WriteFile(sendFile, []byte(wave1), 0o600); err != nil {
		t.Fatalf("write SEND.REC: %v", err)
	}

	// 1. Wave 1: initial baseline stages configured @@ only and drops unconfigured FJ & disabled B@.
	ord1, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "MasterRecordDownload", File: sendFile, GID: -1, DID: -1,
	})
	if err != nil {
		t.Fatalf("SubmitOrder wave1: %v", err)
	}
	pending := d.ListPendingChanges("pending")
	if len(pending) != 1 || pending[0].ID != ord1.ID {
		t.Fatalf("wave1 pending = %+v, want 1 item %q", pending, ord1.ID)
	}
	ch := pending[0]
	if ch.Diff == nil || !ch.Diff.InitialBaseline || !ch.Diff.DeltaOnly ||
		ch.Diff.Added != 3 || ch.Diff.DroppedUnconfigured != 4 || ch.Diff.Category != pendingCategoryAccess {
		t.Fatalf("unexpected wave1 diff: %+v", ch.Diff)
	}
	if len(ch.Batches) != 1 || ch.Batches[0].Address != "@@" || len(ch.Batches[0].Records) != 4 {
		t.Fatalf("expected 4 records (3x Y0 + Y9) for @@ only, got %+v", ch.Batches)
	}

	// 2. Wave 2 (identical dump while wave 1 still unreviewed): must supersede in place (WaveCount=2, still 1 pending).
	ord2, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "MasterRecordDownload", File: sendFile, GID: -1, DID: -1,
	})
	if err != nil {
		t.Fatalf("SubmitOrder wave2: %v", err)
	}
	if ord2.ID != ord1.ID {
		t.Fatalf("expected wave2 to supersede %q in place, got %q", ord1.ID, ord2.ID)
	}
	pending = d.ListPendingChanges("pending")
	if len(pending) != 1 || pending[0].WaveCount != 2 {
		t.Fatalf("expected 1 pending item with WaveCount=2, got %+v", pending)
	}

	// 3. Accept as Baseline (no send): marks status baselined & writes terminal_baseline.json.
	baselined, err := d.AcceptPendingBaseline(ord1.ID, "admin@example.com", "already live on hardware")
	if err != nil {
		t.Fatalf("AcceptPendingBaseline: %v", err)
	}
	if baselined.Status != PendingStatusBaselined || d.PendingChangesCount() != 0 {
		t.Fatalf("unexpected baselined state: %+v (pending=%d)", baselined, d.PendingChangesCount())
	}

	// 4. Restart a brand-new Daemon against the same DataDir: identical wave 3 MUST auto-skip (0 pending!)
	//    and ReadOrderStatus(ord3.ID) must still return StateFinishedOK for legacy HelperXML clients.
	d2 := newHybridBaselineDaemon(t, dataDir, config.PendingFilterConfig{})
	ha2 := helperAdapter{d: d2}
	ord3, err := ha2.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "MasterRecordDownload", File: sendFile, GID: -1, DID: -1,
	})
	if err != nil {
		t.Fatalf("SubmitOrder wave3 after restart: %v", err)
	}
	if d2.PendingChangesCount() != 0 {
		t.Fatalf("identical wave3 should auto-skip, got %d pending", d2.PendingChangesCount())
	}
	if st, ok := ha2.ReadOrderStatus("test", "stream0", ord3.ID); !ok || st.State != orders.StateFinishedOK {
		t.Fatalf("ReadOrderStatus(skipped %q) = (%+v, %v), want FinishedOK", ord3.ID, st, ok)
	}

	// 5. Real delta wave: rec1 unchanged, rec2 group changed 10->20, rec3 revoked (Y1), new badge 0000999 added.
	rec2GroupChanged := make9290Y0("@@", "0000178", "20", "    4:21")
	rec3Revoked := "@@ Y10000383"
	rec4Added := make9290Y0("@@", "0000999", "10", "    0:00")
	wave4 := strings.Join([]string{rec1, rec2GroupChanged, rec3Revoked, rec4Added, "@@ Y9"}, "\r\n") + "\r\n"
	if err := os.WriteFile(sendFile, []byte(wave4), 0o600); err != nil {
		t.Fatalf("write delta SEND.REC: %v", err)
	}
	ord4, err := ha2.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "MasterRecordDownload", File: sendFile, GID: -1, DID: -1,
	})
	if err != nil {
		t.Fatalf("SubmitOrder wave4: %v", err)
	}
	ch4, ok := d2.GetPendingChange(ord4.ID)
	if !ok || ch4.Diff == nil {
		t.Fatalf("missing delta change %q", ord4.ID)
	}
	if ch4.Diff.Added != 1 || ch4.Diff.Modified != 1 || ch4.Diff.Revoked != 1 || ch4.Diff.Unchanged != 1 ||
		ch4.Diff.BalanceOnly != 0 || !ch4.Diff.DeltaOnly {
		t.Fatalf("unexpected delta diff: %+v", ch4.Diff)
	}
	// Only the 3 changed records + trailing @@ Y9 must be staged (unchanged rec1 omitted!).
	if len(ch4.Batches) != 1 || len(ch4.Batches[0].Records) != 4 {
		t.Fatalf("expected 4 delta records (3 changed + Y9), got %+v", ch4.Batches)
	}
	for _, r := range ch4.Batches[0].Records {
		if r == rec1 {
			t.Fatalf("unchanged badge %q leaked into delta batch", rec1)
		}
	}
}

func TestHybridDeltaFilterBalanceOnlyParametersNoopAndDST(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	d := newHybridBaselineDaemon(t, dataDir, config.PendingFilterConfig{
		IgnoreBalanceOnly: true,
		IgnoreClockSync:   true,
	})
	ha := helperAdapter{d: d}

	// Seed baseline with one 9290 badge.
	baseRec := make9290Y0("@@", "0000113", "10", "    0:41")
	d.baseline.RecordMasterBatches(map[string][]string{"@@": {baseRec}})

	// 1. Balance-only Y0 update (0:41 -> 1:15) must be auto-skipped when IgnoreBalanceOnly=true.
	balOnlyRec := make9290Y0("@@", "0000113", "10", "    1:15")
	if _, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "MasterRecordDownload", File: "SEND.REC",
		Data: []byte(balOnlyRec + "\r\n@@ Y9\r\n"), GID: -1, DID: -1,
	}); err != nil {
		t.Fatalf("SubmitOrder balance-only: %v", err)
	}
	if d.PendingChangesCount() != 0 {
		t.Fatalf("expected balance-only wave auto-skipped, got %d pending", d.PendingChangesCount())
	}

	// 2. DateTimeWrite must be auto-skipped when IgnoreClockSync=true.
	if _, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "DateTimeWrite", GID: -1, DID: -1,
	}); err != nil {
		t.Fatalf("SubmitOrder DateTimeWrite: %v", err)
	}
	if d.PendingChangesCount() != 0 {
		t.Fatalf("expected DateTimeWrite auto-skipped, got %d pending", d.PendingChangesCount())
	}

	// 3. Standalone commit-only PARA.rec (@@ >9) must be auto-skipped.
	if _, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "TransparentDataDownload", File: "PARA.rec",
		Data: []byte("000-00\r\n@@ >9\r\n"), GID: -1, DID: -1,
	}); err != nil {
		t.Fatalf("SubmitOrder PARA.rec: %v", err)
	}
	if d.PendingChangesCount() != 0 {
		t.Fatalf("expected commit-only PARA.rec auto-skipped, got %d pending", d.PendingChangesCount())
	}

	// 4. Unconfigured ZUTRITT.1026 (DB) must be auto-skipped completely.
	if _, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "ParameterDownload", File: "ZUTRITT.1026",
		Data: []byte("DB >3L0100000-\r\nDB >9\r\n"), GID: -1, DID: -1,
	}); err != nil {
		t.Fatalf("SubmitOrder unconfigured ZUTRITT.1026: %v", err)
	}
	if d.PendingChangesCount() != 0 {
		t.Fatalf("expected unconfigured ZUTRITT.1026 auto-skipped, got %d pending", d.PendingChangesCount())
	}

	// 5. ParameterDownload (ZUTRITT.0) with multi-line >3p89 and >3p99 sentinel:
	//    initial stages, AcceptPendingBaseline saves it, repeat auto-skips, modified >3p20 stages full ordered set with slot diff.
	zBase := strings.Join([]string{
		"@@ >3p0100002359FF00007FFF0000",
		"@@ >3p2006002100F88000004F0000",
		"@@ >3p890000000000000000000000",
		"@@ >3p8907001700F8000000030000",
		"@@ >3p9900002359FE000000080000",
		"@@ >3p990000000000000000000000",
		"@@ >9",
	}, "\r\n") + "\r\n"
	ordZ1, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "ParameterDownload", File: "ZUTRITT.0",
		Data: []byte(zBase), GID: -1, DID: -1,
	})
	if err != nil {
		t.Fatalf("SubmitOrder ZUTRITT.0 initial: %v", err)
	}
	if _, err := d.AcceptPendingBaseline(ordZ1.ID, "admin", "seed"); err != nil {
		t.Fatalf("AcceptPendingBaseline ZUTRITT.0: %v", err)
	}
	// Identical repeat auto-skips.
	if _, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "ParameterDownload", File: "ZUTRITT.0",
		Data: []byte(zBase), GID: -1, DID: -1,
	}); err != nil {
		t.Fatalf("SubmitOrder ZUTRITT.0 repeat: %v", err)
	}
	if d.PendingChangesCount() != 0 {
		t.Fatalf("expected identical ZUTRITT.0 auto-skipped, got %d pending", d.PendingChangesCount())
	}
	// Modify >3p20: stages full 7 lines (preserving multi-line >3p89 and >3p99!) and reports ~>3p20 in Diff.
	zMod := strings.Replace(zBase, "@@ >3p2006002100F88000004F0000", "@@ >3p2006002200F88000004F0000", 1)
	ordZ2, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "ParameterDownload", File: "ZUTRITT.0",
		Data: []byte(zMod), GID: -1, DID: -1,
	})
	if err != nil {
		t.Fatalf("SubmitOrder ZUTRITT.0 modified: %v", err)
	}
	chZ2, ok := d.GetPendingChange(ordZ2.ID)
	if !ok || chZ2.Diff == nil || chZ2.Diff.Modified != 1 || chZ2.Diff.Unchanged != 5 || !strings.Contains(chZ2.Diff.Details, "~>3p20") {
		t.Fatalf("unexpected ZUTRITT.0 diff: %+v", chZ2.Diff)
	}
	if chZ2.RecordCount != 7 {
		t.Fatalf("expected full 7-record parameter set preserved on change, got %d", chZ2.RecordCount)
	}

	// 6. DaylightSavingTime: stages once, baselining skips subsequent waves for the same year.
	ordDST, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "DaylightSavingTime", GID: -1, DID: -1,
	})
	if err != nil {
		t.Fatalf("SubmitOrder DST: %v", err)
	}
	if _, err := d.AcceptPendingBaseline(ordDST.ID, "admin", "dst already synced"); err != nil {
		t.Fatalf("AcceptPendingBaseline DST: %v", err)
	}
	if _, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "DaylightSavingTime", GID: -1, DID: -1,
	}); err != nil {
		t.Fatalf("SubmitOrder DST repeat: %v", err)
	}
	// Only chZ2 should still be pending.
	if d.PendingChangesCount() != 1 {
		t.Fatalf("expected DST repeat auto-skipped (1 pending left), got %d", d.PendingChangesCount())
	}

	// 7. InvalidateAddress forces next DST wave to stage again.
	d.baseline.InvalidateAddress("@@")
	if _, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "DaylightSavingTime", GID: -1, DID: -1,
	}); err != nil {
		t.Fatalf("SubmitOrder DST after invalidate: %v", err)
	}
	if d.PendingChangesCount() != 2 {
		t.Fatalf("expected DST to re-stage after InvalidateAddress, got %d pending", d.PendingChangesCount())
	}
}

func TestY0AccessProjectionAcrossAllHardwareLayouts(t *testing.T) {
	t.Parallel()

	// 174-char 9340BN HR1: balance change ignored, tariff change detected.
	hr1A := "CA Y0000011301400FFFF00    0:41     3.0    0:00    0:00" + strings.Repeat("0", 71) + "    0:00    0:00    0:00    0:00    0:00    0:00"
	hr1Bal := "CA Y0000011301400FFFF00   12:34    15.5    1:00    2:00" + strings.Repeat("0", 71) + "    1:00    2:00    3:00    4:00    5:00    6:00"
	hr1Tar := "CA Y0000011302400FFFF00    0:41     3.0    0:00    0:00" + strings.Repeat("0", 71) + "    0:00    0:00    0:00    0:00    0:00    0:00"
	if len(hr1A) != y0Len9340HR1 {
		t.Fatalf("hr1A len=%d, want %d", len(hr1A), y0Len9340HR1)
	}
	if y0AccessProjection(hr1A) != y0AccessProjection(hr1Bal) {
		t.Fatal("HR1 balance-only change should have identical access projection")
	}
	if y0AccessProjection(hr1A) == y0AccessProjection(hr1Tar) {
		t.Fatal("HR1 tariff change must produce different access projection")
	}

	// 175-char WIDE-TERM: balance change ignored, name change detected.
	wideA := "EA Y0000011300400FFFF00    0:00     7.0    0:00    0:00" + "0000000000000000" + "Alice Smith" + strings.Repeat(" ", 44) + "    0:00    0:00    0:00    0:00    0:00    0:000"
	wideBal := "EA Y0000011300400FFFF00    9:15     6.0    0:00    0:00" + "0000000000000000" + "Alice Smith" + strings.Repeat(" ", 44) + "    1:00    0:00    0:00    0:00    0:00    0:000"
	wideName := "EA Y0000011300400FFFF00    0:00     7.0    0:00    0:00" + "0000000000000000" + "Bob   Smith" + strings.Repeat(" ", 44) + "    0:00    0:00    0:00    0:00    0:00    0:000"
	if len(wideA) != y0LenWideTerm {
		t.Fatalf("wideA len=%d, want %d", len(wideA), y0LenWideTerm)
	}
	if y0AccessProjection(wideA) != y0AccessProjection(wideBal) {
		t.Fatal("WIDE-TERM balance-only change should have identical access projection")
	}
	if y0AccessProjection(wideA) == y0AccessProjection(wideName) {
		t.Fatal("WIDE-TERM name change must produce different access projection")
	}
}
