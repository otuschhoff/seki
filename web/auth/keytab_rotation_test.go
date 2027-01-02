package auth

import (
	"context"
	"testing"
	"time"
)

func TestStandaloneKeytabRotator_ValidationAndLifecycle(t *testing.T) {
	t.Parallel()

	if _, err := NewStandaloneKeytabRotator("", "/tmp/test.keytab", KeytabRotationOptions{}); err == nil {
		t.Fatal("expected error for empty domain")
	}
	if _, err := NewStandaloneKeytabRotator("corp.example.com", "", KeytabRotationOptions{}); err == nil {
		t.Fatal("expected error for empty keytab path")
	}

	// Construction via adkit must be strictly I/O-free even if the keytab path does not exist yet.
	rot, err := NewStandaloneKeytabRotator("corp.example.com", "/nonexistent/seki.keytab", KeytabRotationOptions{
		Principal:           "svc_sekiweb",
		Interval:            30 * 24 * time.Hour,
		Background:          true,
		RetainPreviousKVNOs: 1,
		AdditionalSPNs:      []string{"HTTP/seki.corp.example.com"},
	})
	if err != nil {
		t.Fatalf("NewStandaloneKeytabRotator: %v", err)
	}
	st := rot.RotationStatus()
	if !st.Enabled || !st.Background || st.Interval != 30*24*time.Hour {
		t.Errorf("unexpected initial RotationStatus: %+v", st)
	}
	if closeErr := rot.Close(context.Background()); closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}

	// Mutually exclusive RetainPreviousKVNOs + DropPreviousKVNOs must fail closed.
	if _, badErr := NewStandaloneKeytabRotator("corp.example.com", "/nonexistent/seki.keytab", KeytabRotationOptions{
		RetainPreviousKVNOs: 1,
		DropPreviousKVNOs:   true,
	}); badErr == nil {
		t.Fatal("expected error when combining RetainPreviousKVNOs > 0 with DropPreviousKVNOs")
	}
}

func TestKeytabNegotiateVerifier_NilReloadSafe(t *testing.T) {
	t.Parallel()

	var nilVerifier *KeytabNegotiateVerifier
	if err := nilVerifier.Reload(); err != nil {
		t.Fatalf("nil verifier Reload returned error: %v", err)
	}

	var nilRotator *StandaloneKeytabRotator
	if err := nilRotator.StartPasswordRotation(); err == nil {
		t.Fatal("expected error on nil rotator StartPasswordRotation")
	}
	if _, err := nilRotator.RotatePassword(t.Context()); err == nil {
		t.Fatal("expected error on nil rotator RotatePassword")
	}
	if _, err := nilRotator.RotatePasswordIfDue(t.Context()); err == nil {
		t.Fatal("expected error on nil rotator RotatePasswordIfDue")
	}
	if err := nilRotator.Close(t.Context()); err != nil {
		t.Fatalf("nil rotator Close returned error: %v", err)
	}
}
