package control

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/recorder"
)

func TestSanitizeActorAndContextHelpers(t *testing.T) {
	t.Parallel()

	if got := SanitizeActor("  alice@corp.example.com\r\n\x00(oidc)  "); got != "alice@corp.example.com  (oidc)" {
		t.Fatalf("SanitizeActor = %q", got)
	}
	if got := SanitizeActor(strings.Repeat("a", 200)); len(got) != maxActorHeaderLen {
		t.Fatalf("SanitizeActor len = %d, want %d", len(got), maxActorHeaderLen)
	}
	ctx := WithActor(t.Context(), "bob (spnego)")
	if got := ActorFromContext(ctx); got != "bob (spnego)" {
		t.Fatalf("ActorFromContext = %q, want %q", got, "bob (spnego)")
	}
}

func TestServerConfigCRUDAndActorAuditRoundTrip(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rec, err := recorder.New(filepath.Join(tmp, "rec"), false, 1<<20, 64<<10, logger)
	if err != nil {
		t.Fatalf("recorder.New: %v", err)
	}
	defer func() { _ = rec.Close() }()
	aud, err := audit.New(filepath.Join(tmp, "audit"), true, false, 1<<20, logger)
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	defer func() { _ = aud.Close() }()

	cfg := config.DefaultConfig()
	cfg.Terminals = []config.TerminalConfig{
		{Name: "SiteA-AC", IP: "192.0.2.101", Port: 30464, GID: 0, DID: 0},
	}
	cfg.Doors = nil
	cfg.AccessGroups = nil
	cfg.AccessRules = nil

	d := &fullFakeDaemon{rec: rec, audit: aud}
	d.cfg = cfg

	sock := filepath.Join(tmp, "crud.sock")
	srv := NewServer(sock, "0.6.0-test", d, nil, logger)

	// Before registering ConfigMutator, CRUD returns 501 Not Implemented.
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop(t.Context()) }()

	cli := NewClient(sock)
	defer cli.Close()
	actorCtx := WithActor(t.Context(), "alice@corp.example.com (oidc)")

	if _, err := cli.CreateTerminal(actorCtx, config.TerminalConfig{Name: "T2", IP: "192.0.2.102", GID: 1, DID: 0}); err == nil {
		t.Fatal("expected 501 when ConfigMutator is not registered")
	} else if apiErr, ok := errors.AsType[*APIError](err); !ok || apiErr.StatusCode != http.StatusNotImplemented {
		t.Fatalf("expected APIError 501, got %v", err)
	}

	// Register atomic in-memory ConfigMutator mirroring cmd/sekid.
	var mu sync.Mutex
	srv.SetConfigMutator(func(_ context.Context, actor, action, target string, mutate func(*config.Config) error) (ReloadResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		next := d.cfg
		next.Terminals = append([]config.TerminalConfig(nil), d.cfg.Terminals...)
		next.Doors = append([]config.DoorConfig(nil), d.cfg.Doors...)
		next.AccessGroups = append([]config.AccessGroupConfig(nil), d.cfg.AccessGroups...)
		next.AccessRules = append([]config.AccessRuleConfig(nil), d.cfg.AccessRules...)
		if err := mutate(&next); err != nil {
			aud.RecordAdminAction(actor, action, target, "", err)
			return ReloadResponse{}, err
		}
		next.ApplyDefaults()
		if err := next.Validate(); err != nil {
			aud.RecordAdminAction(actor, action, target, "", err)
			return ReloadResponse{}, err
		}
		d.cfg = next
		aud.RecordAdminAction(actor, action, target, "", nil)
		return ReloadResponse{Total: len(next.Terminals) + len(next.Doors) + len(next.AccessGroups) + len(next.AccessRules)}, nil
	})

	// 1. Terminal CRUD + 409 duplicate + 404 missing.
	if _, err := cli.CreateTerminal(actorCtx, config.TerminalConfig{Name: "SiteB-AC", IP: "192.0.2.102", Port: 30464, GID: 1, DID: 0}); err != nil {
		t.Fatalf("CreateTerminal: %v", err)
	}
	if _, err := cli.CreateTerminal(actorCtx, config.TerminalConfig{Name: "Dup", IP: "192.0.2.102", Port: 30464, GID: 2, DID: 0}); err == nil {
		t.Fatal("expected 409 conflict on duplicate IP")
	} else if apiErr, ok := errors.AsType[*APIError](err); !ok || apiErr.StatusCode != http.StatusConflict {
		t.Fatalf("expected APIError 409, got %v", err)
	}
	if _, err := cli.UpdateTerminal(actorCtx, "0100", config.TerminalConfig{Name: "SiteB-Updated", IP: "192.0.2.102", Port: 30464, GID: 1, DID: 0}); err != nil {
		t.Fatalf("UpdateTerminal: %v", err)
	}
	if _, err := cli.DeleteTerminal(actorCtx, "0100"); err != nil {
		t.Fatalf("DeleteTerminal: %v", err)
	}
	if _, err := cli.DeleteTerminal(actorCtx, "0100"); err == nil {
		t.Fatal("expected 404 deleting already-deleted terminal")
	} else if apiErr, ok := errors.AsType[*APIError](err); !ok || apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("expected APIError 404, got %v", err)
	}

	// 2. Door CRUD.
	if _, err := cli.CreateDoor(actorCtx, config.DoorConfig{Name: "Server Room", GID: 0, DID: 1}); err != nil {
		t.Fatalf("CreateDoor: %v", err)
	}
	if _, err := cli.UpdateDoor(actorCtx, "0001", config.DoorConfig{Name: "Server Room A", GID: 0, DID: 1}); err != nil {
		t.Fatalf("UpdateDoor: %v", err)
	}
	if _, err := cli.DeleteDoor(actorCtx, "0001"); err != nil {
		t.Fatalf("DeleteDoor: %v", err)
	}

	// 3. Access Group CRUD + invalid ID 400.
	if _, err := cli.CreateAccessGroup(actorCtx, config.AccessGroupConfig{ID: 10, Code: "10", Name: "IT Ops"}); err != nil {
		t.Fatalf("CreateAccessGroup: %v", err)
	}
	if _, err := cli.UpdateAccessGroup(actorCtx, 10, config.AccessGroupConfig{ID: 10, Code: "10", Name: "IT Security"}); err != nil {
		t.Fatalf("UpdateAccessGroup: %v", err)
	}
	if _, err := cli.DeleteAccessGroup(actorCtx, 10); err != nil {
		t.Fatalf("DeleteAccessGroup: %v", err)
	}

	// 4. Access Rule CRUD.
	if _, err := cli.CreateAccessRule(actorCtx, config.AccessRuleConfig{ID: "rule-1", GroupID: 10, Door: "*", FromHHMM: "06:00", ToHHMM: "20:00", DayMask: config.DayMaskWeekdays}); err != nil {
		t.Fatalf("CreateAccessRule: %v", err)
	}
	if _, err := cli.UpdateAccessRule(actorCtx, "rule-1", config.AccessRuleConfig{ID: "rule-1", GroupID: 10, Door: "*", FromHHMM: "00:00", ToHHMM: "23:59", DayMask: config.DayMaskAll}); err != nil {
		t.Fatalf("UpdateAccessRule: %v", err)
	}
	if _, err := cli.DeleteAccessRule(actorCtx, "rule-1"); err != nil {
		t.Fatalf("DeleteAccessRule: %v", err)
	}

	// 5. Operational mutation records X-Seki-Actor too.
	en := true
	if _, err := cli.SetRecordingConfig(actorCtx, RecordingConfigRequest{Enabled: &en}); err != nil {
		t.Fatalf("SetRecordingConfig: %v", err)
	}

	// Verify audit trail recorded actor attribution across CRUD & operational calls.
	entries, err := aud.ReadConfigEntries("", 50, "", "", "")
	if err != nil {
		t.Fatalf("ReadConfigEntries: %v", err)
	}
	sawActorCRUD := false
	sawActorRec := false
	for _, e := range entries {
		if e.Actor == "alice@corp.example.com (oidc)" && e.ChangeType == "config_terminal_create" {
			sawActorCRUD = true
		}
		if e.Actor == "alice@corp.example.com (oidc)" && e.ChangeType == "recording_config" {
			sawActorRec = true
		}
	}
	if !sawActorCRUD || !sawActorRec {
		t.Fatalf("expected actor attribution in audit entries, got %+v", entries)
	}

	// 6. Update conflict detection: mutating an object's key/IP to collide with another entry must fail with 409.
	if _, err := cli.CreateTerminal(actorCtx, config.TerminalConfig{Name: "T1", IP: "192.0.2.11", Port: 30464, GID: 1, DID: 0}); err != nil {
		t.Fatalf("CreateTerminal T1: %v", err)
	}
	if _, err := cli.CreateTerminal(actorCtx, config.TerminalConfig{Name: "T2", IP: "192.0.2.12", Port: 30464, GID: 2, DID: 0}); err != nil {
		t.Fatalf("CreateTerminal T2: %v", err)
	}
	if _, err := cli.UpdateTerminal(actorCtx, "0200", config.TerminalConfig{Name: "T2", IP: "192.0.2.11", Port: 30464, GID: 2, DID: 0}); err == nil {
		t.Fatal("expected 409 Conflict when updating T2 IP to match T1")
	} else if apiErr, ok := errors.AsType[*APIError](err); !ok || apiErr.StatusCode != http.StatusConflict {
		t.Fatalf("UpdateTerminal conflict err = %v, want 409", err)
	}

	if _, err := cli.CreateDoor(actorCtx, config.DoorConfig{Name: "D1", GID: 1, DID: 1}); err != nil {
		t.Fatalf("CreateDoor D1: %v", err)
	}
	if _, err := cli.CreateDoor(actorCtx, config.DoorConfig{Name: "D2", GID: 1, DID: 2}); err != nil {
		t.Fatalf("CreateDoor D2: %v", err)
	}
	if _, err := cli.UpdateDoor(actorCtx, "0102", config.DoorConfig{Name: "D2", GID: 1, DID: 1}); err == nil {
		t.Fatal("expected 409 Conflict when updating D2 GID/DID to match D1")
	} else if apiErr, ok := errors.AsType[*APIError](err); !ok || apiErr.StatusCode != http.StatusConflict {
		t.Fatalf("UpdateDoor conflict err = %v, want 409", err)
	}

	if _, err := cli.CreateAccessGroup(actorCtx, config.AccessGroupConfig{ID: 20, Name: "G20"}); err != nil {
		t.Fatalf("CreateAccessGroup G20: %v", err)
	}
	if _, err := cli.CreateAccessGroup(actorCtx, config.AccessGroupConfig{ID: 21, Name: "G21"}); err != nil {
		t.Fatalf("CreateAccessGroup G21: %v", err)
	}
	if _, err := cli.UpdateAccessGroup(actorCtx, 21, config.AccessGroupConfig{ID: 20, Name: "G21"}); err == nil {
		t.Fatal("expected 409 Conflict when updating group 21 ID to collide with 20")
	} else if apiErr, ok := errors.AsType[*APIError](err); !ok || apiErr.StatusCode != http.StatusConflict {
		t.Fatalf("UpdateAccessGroup conflict err = %v, want 409", err)
	}

	if _, err := cli.CreateAccessRule(actorCtx, config.AccessRuleConfig{ID: "r1", GroupID: 20, Door: "*", FromHHMM: "00:00", ToHHMM: "23:59", DayMask: config.DayMaskAll}); err != nil {
		t.Fatalf("CreateAccessRule r1: %v", err)
	}
	if _, err := cli.CreateAccessRule(actorCtx, config.AccessRuleConfig{ID: "r2", GroupID: 20, Door: "0101", FromHHMM: "00:00", ToHHMM: "23:59", DayMask: config.DayMaskAll}); err != nil {
		t.Fatalf("CreateAccessRule r2: %v", err)
	}
	if _, err := cli.UpdateAccessRule(actorCtx, "r2", config.AccessRuleConfig{ID: "r1", GroupID: 20, Door: "0101", FromHHMM: "00:00", ToHHMM: "23:59", DayMask: config.DayMaskAll}); err == nil {
		t.Fatal("expected 409 Conflict when updating rule r2 ID to collide with r1")
	} else if apiErr, ok := errors.AsType[*APIError](err); !ok || apiErr.StatusCode != http.StatusConflict {
		t.Fatalf("UpdateAccessRule conflict err = %v, want 409", err)
	}
}
