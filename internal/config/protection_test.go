package config

import (
	"encoding/json"
	"errors"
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

func TestProofOfWorkRequiresSecurePublicOrigin(t *testing.T) {
	isolateEnv(t)
	for _, tc := range []struct {
		origin      string
		unavailable bool
	}{
		{"http://192.168.10.2:8080", true},
		{"http://pad.example", true},
		{"http://localhost:8080", false},
		{"http://127.0.0.1:8080", false},
		{"http://[::1]:8080", false},
		{"https://pad.example", false},
	} {
		t.Run(tc.origin, func(t *testing.T) {
			cfg, err := Load(writeConfig(t, "[server]\npublic_url = '"+tc.origin+"'\nallow_insecure_http = true"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Protection.PoW.Secret = "synthetic-secret"
			base, err := cfg.ResolveSettings(nil)
			if err != nil || (base.ProofOfWorkUnavailable != "") != tc.unavailable {
				t.Fatalf("verification availability: %q, %v", base.ProofOfWorkUnavailable, err)
			}
			for _, key := range []string{"protection.pow.create_enabled", "protection.pow.export_enabled"} {
				_, err := cfg.ResolveSettings(settings.Overrides{key: json.RawMessage("true")})
				if !tc.unavailable && err != nil {
					t.Fatal(err)
				}
				if tc.unavailable {
					invalid, ok := errors.AsType[*settings.ValidationError](err)
					if !ok || len(invalid.Issues) != 1 || invalid.Issues[0].Field != key || !strings.Contains(invalid.Issues[0].Message, "HTTPS") {
						t.Fatalf("missing HTTPS validation: %v", err)
					}
				}
			}
		})
	}
	_, err := Load(writeConfig(t, "[server]\npublic_url='http://192.168.10.2:8080'\nallow_insecure_http=true\n[protection.pow]\ncreate_enabled=true\nsecret='synthetic-secret'"))
	if err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("HTTP startup with verification: %v", err)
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
