package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestProtectionConfiguration(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RuntimeConfig.RefreshInterval != 15*time.Second || cfg.Protection.Limits.Create.PerMinute != 120 {
		t.Fatalf("invalid defaults: %+v", cfg.Protection)
	}
	resolved, err := cfg.ResolveSettings(settings.Overrides{"protection.limits.create.per_minute": json.RawMessage("45"), "protection.limits.create.burst": json.RawMessage("8")})
	if err != nil || resolved.Protection.Limits.Create.PerMinute != 45 || resolved.Protection.Limits.Create.Burst != 8 {
		t.Fatalf("override: %+v %v", resolved, err)
	}
	for _, patch := range []settings.Overrides{
		{"protection.pow.create_enabled": json.RawMessage("true")},
		{"protection.limits.create.burst": json.RawMessage("0")},
		{"protection.tracker_capacity": json.RawMessage("0")},
	} {
		if _, err := cfg.ResolveSettings(patch); err == nil {
			t.Fatalf("accepted invalid patch: %+v", patch)
		}
	}
	cfg.Protection.PoW.Secret = "private-test-secret"
	resolved, err = cfg.ResolveSettings(settings.Overrides{"protection.pow.create_enabled": json.RawMessage("true")})
	if err != nil || !resolved.Protection.PoW.CreateEnabled {
		t.Fatal(err)
	}
	raw, err := json.Marshal(resolved)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private-test-secret") {
		t.Fatal("secret escaped")
	}
}

func TestProtectionIdleDurationUsesItsOwnBounds(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := cfg.ResolveSettings(settings.Overrides{"protection.idle_ttl": json.RawMessage("3600000")})
	if err != nil || resolved.Protection.IdleTTL != time.Hour {
		t.Fatal("valid one-hour TTL rejected", err)
	}
	for _, raw := range []string{"86400001", "9223372036854775807"} {
		if _, err := cfg.ResolveSettings(settings.Overrides{"protection.idle_ttl": json.RawMessage(raw)}); err == nil {
			t.Fatal("invalid TTL accepted", raw)
		}
	}
	if _, err := cfg.ResolveSettings(settings.Overrides{"code_execution.preload_timeout": json.RawMessage("3600000")}); err == nil {
		t.Fatal("preload maximum lost")
	}
}
