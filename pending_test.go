package seki

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/orders"
)

func newTestManualConfirmDaemon(t *testing.T, mode string) *Daemon {
	t.Helper()
	cfg := config.Config{
		ClientName:   "test",
		StreamName:   "stream0",
		UDPListen:    "127.0.0.1:0",
		HostIP:       "127.0.0.1",
		DataDir:      t.TempDir(),
		TerminalMode: mode,
		Audit: config.AuditConfig{
			ConfigEnabled: true,
		},
		Terminals: []config.TerminalConfig{
			{
				Name:  "AC-0000",
				IP:    "127.0.0.1",
				Port:  30464,
				GID:   0,
				DID:   0,
				Model: "9700",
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

func TestManualConfirmStagingApproveRejectAndModeSwitch(t *testing.T) {
	d := newTestManualConfirmDaemon(t, config.TerminalModeManualConfirm)
	if got := d.TerminalMode(); got != config.TerminalModeManualConfirm {
		t.Fatalf("TerminalMode()=%q, want %q", got, config.TerminalModeManualConfirm)
	}

	// Stage a batch via SendBatches: must queue without touching the UDP engine.
	byAddr := map[string][]string{
		"@@": {"@@ Y0 0000001234", "@@ >9"},
	}
	if err := d.SendBatches(t.Context(), byAddr); err != nil {
		t.Fatalf("SendBatches staged: %v", err)
	}
	if err := d.BroadcastCommit(t.Context()); err != nil {
		t.Fatalf("BroadcastCommit staged: %v", err)
	}
	if err := d.SyncDateTime(t.Context(), time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("SyncDateTime staged: %v", err)
	}
	if err := d.ResetTerminal(t.Context(), "@@"); err != nil {
		t.Fatalf("ResetTerminal staged: %v", err)
	}

	if cnt := d.PendingChangesCount(); cnt != 4 {
		t.Fatalf("PendingChangesCount()=%d, want 4", cnt)
	}

	list := d.ListPendingChanges("pending")
	if len(list) != 4 {
		t.Fatalf("ListPendingChanges(pending)=%d, want 4", len(list))
	}
	// Verify raw records are preserved verbatim for operator inspection.
	firstBatchChange := list[len(list)-1]
	if len(firstBatchChange.Batches) != 1 || len(firstBatchChange.Batches[0].Records) != 2 {
		t.Fatalf("unexpected staged batches: %+v", firstBatchChange.Batches)
	}
	if firstBatchChange.Batches[0].Records[0] != "@@ Y0 0000001234" {
		t.Fatalf("unexpected raw record: %q", firstBatchChange.Batches[0].Records[0])
	}

	// Reject one change and verify double-reject returns ErrPendingNotActionable.
	rej, err := d.RejectPendingChange(firstBatchChange.ID, "admin@example.com", "not needed")
	if err != nil {
		t.Fatalf("RejectPendingChange: %v", err)
	}
	if rej.Status != PendingStatusRejected || rej.DecidedBy != "admin@example.com" {
		t.Fatalf("unexpected rejected change: %+v", rej)
	}
	if _, err := d.RejectPendingChange(firstBatchChange.ID, "admin@example.com", "again"); !errors.Is(err, ErrPendingNotActionable) {
		t.Fatalf("expected ErrPendingNotActionable on double reject, got %v", err)
	}

	// Switch to read-only at runtime: approving must fail closed with ErrReadOnlyMode.
	if mode, err := d.SetTerminalMode(config.TerminalModeReadOnly, "admin@example.com"); err != nil || mode != config.TerminalModeReadOnly {
		t.Fatalf("SetTerminalMode(read-only): mode=%q err=%v", mode, err)
	}
	if _, err := d.ApprovePendingChange(t.Context(), list[0].ID, "admin@example.com", ""); !errors.Is(err, ErrReadOnlyMode) {
		t.Fatalf("expected ErrReadOnlyMode while in read-only mode, got %v", err)
	}

	// Switch back to manual-confirm and stage a custom callback to verify ApprovePendingChange executes once.
	if _, err := d.SetTerminalMode(config.TerminalModeManualConfirm, "admin@example.com"); err != nil {
		t.Fatalf("SetTerminalMode(manual-confirm): %v", err)
	}
	applied := 0
	ch, err := d.StagePendingBatches("test-sync", "badge_sync", "1 badge update", map[string][]string{"@@": {"@@ Y0 9999"}}, func(context.Context) error {
		applied++
		return nil
	})
	if err != nil {
		t.Fatalf("StagePendingBatches: %v", err)
	}
	approved, err := d.ApprovePendingChange(t.Context(), ch.ID, "admin@example.com", "verified raw record")
	if err != nil {
		t.Fatalf("ApprovePendingChange: %v", err)
	}
	if applied != 1 || approved.Status != PendingStatusApplied || approved.DecisionNote != "verified raw record" {
		t.Fatalf("unexpected approve outcome: applied=%d ch=%+v", applied, approved)
	}
	// Double-approve must fail closed with ErrPendingNotActionable and never re-run applyFn.
	if _, err := d.ApprovePendingChange(t.Context(), ch.ID, "admin@example.com", "retry"); !errors.Is(err, ErrPendingNotActionable) {
		t.Fatalf("expected ErrPendingNotActionable on double approve, got %v", err)
	}
	if applied != 1 {
		t.Fatalf("applyFn executed %d times, want 1", applied)
	}

	// Invalid mode must be rejected cleanly.
	if _, err := d.SetTerminalMode("invalid-mode", "admin@example.com"); err == nil {
		t.Fatal("expected error for invalid terminal_mode")
	}

	// Verify config audit trail recorded mode transitions, approval, and rejection.
	cfgAudit, err := d.AuditTrail().ReadConfigEntries("", 50, "", "", "")
	if err != nil {
		t.Fatalf("ReadConfigEntries: %v", err)
	}
	if len(cfgAudit) < 4 {
		t.Fatalf("expected >=4 config audit entries (reject, 2x mode change, approve), got %d", len(cfgAudit))
	}

	// Verify helperAdapter stages orders in manual-confirm mode and resolves ReadOrderStatus for both explicit ID and empty Section="".
	ha := helperAdapter{d: d}
	ord, err := ha.SubmitOrder(t.Context(), orders.OrderRequest{
		Client: "test", Stream: "stream0", OrderType: "DateTimeWrite", GID: -1, DID: -1,
	})
	if err != nil {
		t.Fatalf("helperAdapter.SubmitOrder: %v", err)
	}
	if got, ok := ha.ReadOrderStatus("test", "stream0", ord.ID); !ok || got.ID != ord.ID || got.State != orders.StateFinishedOK {
		t.Fatalf("ReadOrderStatus(id): got=(%+v, %v)", got, ok)
	}
	if got, ok := ha.ReadOrderStatus("test", "stream0", ""); !ok || got.ID != ord.ID || got.State != orders.StateFinishedOK {
		t.Fatalf("ReadOrderStatus(latest): got=(%+v, %v)", got, ok)
	}
	listed := ha.ListOrders("test", "stream0")
	foundStaged := false
	for _, lo := range listed {
		if lo.ID == ord.ID && lo.State == orders.StateFinishedOK {
			foundStaged = true
		}
	}
	if !foundStaged {
		t.Fatalf("ListOrders missing staged helperxml order %q: %+v", ord.ID, listed)
	}
}
