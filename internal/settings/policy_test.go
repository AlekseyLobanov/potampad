package settings_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestPolicy(t *testing.T) {
	base := settings.DefaultPolicy()
	if base.TTL != 7*24*time.Hour || base.Analytics.RapidInputChars != 80 ||
		base.Analytics.RapidInputWindow != time.Second || base.History.GroupPause != time.Second ||
		base.History.GroupMaxAge != time.Minute || base.SchemaVersion != 1 {
		t.Fatalf("unexpected defaults: %+v", base)
	}

	effective, err := settings.Resolve(base, settings.Overrides{
		"room_defaults.history.group_pause":   json.RawMessage("250"),
		"room_defaults.history.group_max_age": json.RawMessage("500"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if effective.History.GroupPause != 250*time.Millisecond || effective.History.GroupMaxAge != 500*time.Millisecond {
		t.Fatalf("wrong group boundaries: %+v", effective.History)
	}
	effective.AllowedLanguages[0] = "changed"
	if base.AllowedLanguages[0] != "plaintext" {
		t.Fatal("snapshot shares its language slice with the source")
	}

	for _, tc := range []struct{ field, raw string }{
		{"room_defaults.history.group_pause", "0"},
		{"room_defaults.history.group_max_age", "0"},
		{"room_defaults.history.group_max_age", "1.5"},
		{"room_defaults.history.group_max_age", "9223372036854775807"},
		{"room_defaults.allowed_languages", "[]"},
		{"room_defaults.allowed_languages", `["plaintext", "python", "python"]`},
		{"room_defaults.analytics.rapid_input_chars", `"80"`},
		{"room_defaults.analytics.large_deletion_ratio", "1.1"},
		{"room_defaults.schema_version", "2"},
	} {
		t.Run(tc.field+"/"+tc.raw, func(t *testing.T) {
			if _, err := settings.Resolve(base, settings.Overrides{tc.field: json.RawMessage(tc.raw)}); err == nil {
				t.Fatal("invalid override accepted")
			}
		})
	}
}

func TestReviewPolicyProjection(t *testing.T) {
	policy := settings.DefaultPolicy()
	guest := settings.ProjectPolicy(policy, false)
	if guest["analytics"] != nil || guest["history"] != nil || guest["sync"].(map[string]any)["batch_interval_ms"] != int64(250) {
		t.Fatalf("wrong guest projection: %+v", guest)
	}
	reviewer := settings.ProjectPolicy(policy, true)
	if reviewer["analytics"].(map[string]any)["rapid_input_chars"] != 80 ||
		reviewer["history"].(map[string]int64)["group_max_age_ms"] != 60000 {
		t.Fatalf("wrong reviewer projection: %+v", reviewer)
	}
}

func TestCursorIdleProjection(t *testing.T) {
	policy := settings.DefaultPolicy()
	if got := settings.ProjectPolicy(policy, false)["presence"].(map[string]int64)["cursor_idle_timeout_ms"]; got != 15000 {
		t.Fatalf("default cursor idle timeout: %d", got)
	}
	policy.Presence.CursorIdleTimeout = 0
	if got := settings.ProjectPolicy(policy, false)["presence"].(map[string]int64)["cursor_idle_timeout_ms"]; got != 15000 {
		t.Fatalf("cursor timeout for existing stored policies: %d", got)
	}
}

func TestTimelineSettings(t *testing.T) {
	base := settings.DefaultPolicy()
	const bucket = "room_defaults.analytics.edits_bucket_seconds"
	const minor = "room_defaults.analytics.timeline_minor_tick_seconds"
	const major = "room_defaults.analytics.timeline_major_tick_seconds"
	defaults := settings.PolicyValues(base)
	if defaults[bucket] != 60 || defaults[minor] != 300 || defaults[major] != 600 {
		t.Errorf("missing timeline defaults: %v, %v, %v", defaults[bucket], defaults[minor], defaults[major])
	}

	override, err := settings.Resolve(base, settings.Overrides{
		bucket: json.RawMessage("30"), minor: json.RawMessage("200"), major: json.RawMessage("800"),
	})
	if err != nil {
		t.Fatal(err)
	}
	projection := settings.ProjectPolicy(override, true)["analytics"].(map[string]any)
	if projection["edits_bucket_seconds"] != 30 || projection["timeline_minor_tick_seconds"] != 200 ||
		projection["timeline_major_tick_seconds"] != 800 {
		t.Fatalf("wrong effective timeline policy: %v", projection)
	}
	for _, values := range []settings.Overrides{
		{bucket: json.RawMessage("0")},
		{minor: json.RawMessage("-1")},
		{major: json.RawMessage("300")},
		{major: json.RawMessage("601")},
		{bucket: json.RawMessage("1.5")},
	} {
		if _, err := settings.Resolve(base, values); err == nil {
			t.Errorf("accepted invalid overrides: %v", values)
		}
	}
}

func TestRoomSessionLifetimeIsBoundedByRoomPolicy(t *testing.T) {
	base := settings.DefaultPolicy()
	const key = "room_defaults.session_ttl"
	configured, err := settings.Resolve(base, settings.Overrides{key: json.RawMessage("86400000")})
	if err != nil {
		t.Fatal(err)
	}
	if v := settings.PolicyValues(configured)[key]; v != int64(86400000) {
		t.Fatalf("configured session ttl = %v", v)
	}
	for _, invalid := range []string{"0", "-1", "604800001"} {
		if _, err := settings.Resolve(base, settings.Overrides{key: json.RawMessage(invalid)}); err == nil {
			t.Errorf("accepted out-of-range session ttl %s", invalid)
		}
	}
}

func TestHistoryRefreshInterval(t *testing.T) {
	const key = "room_defaults.history.refresh_interval"
	base := settings.DefaultPolicy()
	if got := settings.ProjectPolicy(base, true)["history"].(map[string]int64)["refresh_interval_ms"]; got != 5000 {
		t.Fatalf("default refresh interval: %d", got)
	}
	resolved, err := settings.Resolve(base, settings.Overrides{key: json.RawMessage("7000")})
	if err != nil {
		t.Fatal(err)
	}
	if got := settings.ProjectPolicy(resolved, true)["history"].(map[string]int64)["refresh_interval_ms"]; got != 7000 {
		t.Fatalf("overridden refresh interval: %d", got)
	}
	base.History = settings.History{}
	if got := settings.ProjectPolicy(base, true)["history"].(map[string]int64)["refresh_interval_ms"]; got != 5000 {
		t.Fatalf("legacy refresh interval: %d", got)
	}
	for _, raw := range []string{"0", "-1", "1.5", "2147483648"} {
		if _, err := settings.Resolve(settings.DefaultPolicy(), settings.Overrides{key: json.RawMessage(raw)}); err == nil {
			t.Fatalf("invalid refresh interval accepted: %s", raw)
		}
	}
}
