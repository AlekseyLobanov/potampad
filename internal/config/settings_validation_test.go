package config

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestSettingsValidationExplainsRecovery(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ key, value, hint string }{
		{"protection.pow.create_enabled", "true", "secret_file"},
		{"protection.limits.admin_login.burst", "0", "100000"},
		{"room_defaults.presence.ttl", "1000", "heartbeat"},
		{"room_defaults.session_ttl", "604800001", "null"},
		{"room_defaults.default_language", `"unknown"`, "allowed"},
		{"code_execution.preload_retries", "6", "5"},
		{"room_defaults.analytics.timeline_major_tick_seconds", "301000", "multiple"},
		{"reviewer.secret_length", "1", "20"},
		{"room_defaults.unknown", "null", "supported"},
		{"room_defaults.ttl", `"bad"`, "milliseconds"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			_, err := cfg.ResolveSettings(settings.Overrides{tc.key: json.RawMessage(tc.value)})
			var validation *settings.ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("missing field validation: %v", err)
			}
			found := false
			for _, issue := range validation.Issues {
				if issue.Field == tc.key && issue.Message != "" && strings.Contains(issue.Hint, tc.hint) {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing recovery for %s: %+v", tc.key, validation.Issues)
			}
		})
	}
}

func TestContextSettingOverrideAndReset(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	const key = "context_tracking_enabled"
	resolved, err := cfg.ResolveSettings(settings.Overrides{key: json.RawMessage("true")})
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.RoomDefaults.ContextTrackingEnabled || resolved.Values()[key] != true || resolved.Sources[key] != sourceAdmin {
		t.Fatal("context override was not projected for new rooms")
	}
	inherited, err := cfg.ResolveSettings(settings.Overrides{key: json.RawMessage("null")})
	if err != nil || inherited.RoomDefaults.ContextTrackingEnabled || inherited.Values()[key] != false {
		t.Fatalf("reset: %v", err)
	}
}

func TestSessionLifetimeRecoveryUsesAcceptedValues(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	const key = "room_defaults.session_ttl"
	for _, value := range []string{"null", "1000"} {
		if _, err := cfg.ResolveSettings(settings.Overrides{key: json.RawMessage(value)}); err != nil {
			t.Fatalf("recommended session lifetime %s was rejected: %v", value, err)
		}
	}
}

func TestHistoryRefreshSettingSources(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	const key = "room_defaults.history.refresh_interval"
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RoomDefaults.History.RefreshInterval != 5*time.Second {
		t.Fatalf("missing default: %v", cfg.RoomDefaults.History.RefreshInterval)
	}
	t.Setenv("POTAMPAD_ROOM_DEFAULTS_HISTORY_REFRESH_INTERVAL", "6s")
	cfg, err = Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RoomDefaults.History.RefreshInterval != 6*time.Second {
		t.Fatalf("environment override: %v", cfg.RoomDefaults.History.RefreshInterval)
	}
	resolved, err := cfg.ResolveSettings(settings.Overrides{key: json.RawMessage("7000")})
	if err != nil || resolved.Values()[key] != int64(7000) || resolved.Sources[key] != sourceAdmin {
		t.Fatalf("admin override: %+v, %v", resolved.Values(), err)
	}
	inherited, err := cfg.ResolveSettings(settings.Overrides{key: json.RawMessage("null")})
	if err != nil || inherited.Values()[key] != int64(6000) {
		t.Fatalf("inherit: %v", err)
	}
}
