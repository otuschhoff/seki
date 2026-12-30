package seki

import (
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
)

func TestKeepaliveConfigValidationAndDefaults(t *testing.T) {
	t.Parallel()
	var def config.KeepaliveConfig
	if def.EffectiveInterval() != config.DefaultKeepaliveInterval {
		t.Fatalf("EffectiveInterval=%s, want %s", def.EffectiveInterval(), config.DefaultKeepaliveInterval)
	}
	if def.EffectiveTimeout() != config.DefaultKeepaliveTimeout {
		t.Fatalf("EffectiveTimeout=%s, want %s", def.EffectiveTimeout(), config.DefaultKeepaliveTimeout)
	}
	if !def.EffectiveOnlyWhenOffline() || !def.EffectiveICMP() || !def.EffectiveT8Probe() {
		t.Fatal("expected OnlyWhenOffline, ICMP, and T8Probe defaults to be true")
	}

	falseVal := false
	base := config.Config{
		ClientName: "test",
		StreamName: "stream0",
		UDPListen:  "127.0.0.1:0",
		HostIP:     "127.0.0.1",
		DataDir:    t.TempDir(),
		Terminals:  []config.TerminalConfig{{Name: "T1", IP: "127.0.0.1", Port: 30464, GID: 0, DID: 0}},
	}
	base.ApplyDefaults()

	// Interval below 5s rejected when enabled.
	tooFast := base
	tooFast.Keepalive = config.KeepaliveConfig{Enabled: true, Interval: config.Duration(time.Second)}
	if err := tooFast.Validate(); err == nil {
		t.Fatal("expected error for keepalive.interval < 5s")
	}

	// Both icmp and t8_probe disabled rejected when enabled.
	noMethods := base
	noMethods.Keepalive = config.KeepaliveConfig{Enabled: true, ICMP: &falseVal, T8Probe: &falseVal}
	if err := noMethods.Validate(); err == nil {
		t.Fatal("expected error when both icmp and t8_probe are false")
	}

	// Valid enabled config passes and starts/stops cleanly with Daemon.
	valid := base
	valid.Keepalive = config.KeepaliveConfig{
		Enabled:  true,
		Interval: config.Duration(10 * time.Second),
		Timeout:  config.Duration(time.Second),
	}
	d, err := New(valid, WithAppPush(false), WithHelperServer(false))
	if err != nil {
		t.Fatalf("New with keepalive: %v", err)
	}
	if err := d.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := d.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}
