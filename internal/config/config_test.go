package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestExample(t *testing.T) {
	isolateEnv(t)
	cfg, err := Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Driver != "sqlite" || cfg.RoomDefaults.Sync.BatchInterval != 250*time.Millisecond {
		t.Fatal("wrong defaults")
	}
}

func TestExecutionPolicy(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	projection, err := json.Marshal(settings.ProjectPolicy(cfg.RoomDefaults, false)["code_execution"])
	if err != nil {
		t.Fatal(err)
	}
	const defaults = `{"preload_mode":"lazy","preload_timeout_ms":300000,"preload_retries":2,"enabled_by_default":false,"reviewer_can_toggle":true,"allowed_languages":["go","python"],"execution_timeout_ms":5000,"runtime_load_timeout_ms":60000,"max_output_bytes":65536,"min_run_interval_ms":1000,"max_concurrent_runs":1}`
	if string(projection) != defaults {
		t.Fatalf("unexpected defaults: %s", projection)
	}
	for _, invalid := range []string{
		`allowed_languages = ["ruby"]`, `allowed_languages = ["go", "go"]`,
		`execution_timeout = "0s"`, `runtime_load_timeout = "-1s"`, `min_run_interval = "-1ms"`,
		`max_output_bytes = 0`, `max_concurrent_runs = 2`,
	} {
		if _, err := Load(writeConfig(t, "[code_execution]\n"+invalid)); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
	cfg, err = Load(writeConfig(t, "[code_execution]\nenabled_by_default = true\nallowed_languages = []\nmin_run_interval = \"0s\""))
	if err != nil {
		t.Fatal(err)
	}
	values, err := json.Marshal(settings.ProjectPolicy(cfg.RoomDefaults, true)["code_execution"])
	if err != nil || !strings.Contains(string(values), `"allowed_languages":[]`) ||
		!strings.Contains(string(values), `"min_run_interval_ms":0`) {
		t.Fatalf("empty languages or zero interval lost: %s %v", values, err)
	}
}

func TestPrecedence(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("POTAMPAD_ALIAS_ALLOW_CUSTOM", "true")
	t.Setenv("POTAMPAD_METRICS_ENABLED", "true")
	t.Setenv("POTAMPAD_ROOM_DEFAULTS_SYNC_BATCH_INTERVAL", "500ms")
	t.Setenv("POTAMPAD_CREATION_PUBLIC_CREATION_ENABLED", "false")
	t.Setenv("POTAMPAD_ADMIN_TOKEN", "synthetic-token")

	path := writeConfig(t, `
[alias]
allow_custom = false
[metrics]
enabled = false
[room_defaults]
max_participants = 10
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Alias.AllowCustom || cfg.Metrics.Enabled || cfg.RoomDefaults.Sync.BatchInterval != 500*time.Millisecond {
		t.Fatalf("wrong TOML/env precedence: %+v %+v", cfg.Alias, cfg.RoomDefaults.Sync)
	}
	const participants = "room_defaults.max_participants"
	const public = "creation.public_creation_enabled"
	const batch = "room_defaults.sync.batch_interval"
	dto, err := cfg.ResolveSettings(settings.Overrides{
		participants: json.RawMessage("4"),
		public:       json.RawMessage("true"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if dto.RoomDefaults.MaxParticipants != 4 || !dto.Creation.PublicCreationEnabled ||
		dto.Sources[participants] != "admin" || dto.Sources[batch] != "environment" {
		t.Fatalf("wrong overrides or sources: %+v", dto)
	}
	reset, err := cfg.ResolveSettings(settings.Overrides{
		participants: json.RawMessage("null"),
		public:       json.RawMessage("null"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if reset.RoomDefaults.MaxParticipants != 10 || reset.Creation.PublicCreationEnabled ||
		reset.Sources[participants] != "toml" || reset.Sources[public] != "environment" ||
		reset.Sources["room_defaults.ttl"] != "default" {
		t.Fatalf("wrong reset or sources: %+v", reset)
	}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"synthetic-token", "dsn", "token_file", "trusted_proxies"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("settings exposed a deployment value %q", secret)
		}
	}
}

func TestSnapshotAndBatchDefaults(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RoomDefaults.History.SnapshotEveryRevisions != 256 ||
		cfg.RoomDefaults.Sync.BatchInterval.Milliseconds() != 250 || cfg.Archive.ActiveSnapshots {
		t.Fatalf("unexpected defaults: %+v %+v", cfg.RoomDefaults, cfg.Archive)
	}
	t.Setenv("POTAMPAD_ROOM_DEFAULTS_HISTORY_SNAPSHOT_EVERY_REVISIONS", "512")
	t.Setenv("POTAMPAD_ROOM_DEFAULTS_SYNC_BATCH_INTERVAL", "350ms")
	t.Setenv("POTAMPAD_ARCHIVE_ACTIVE_SNAPSHOTS", "true")
	cfg, err = Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RoomDefaults.History.SnapshotEveryRevisions != 512 ||
		cfg.RoomDefaults.Sync.BatchInterval.Milliseconds() != 350 || !cfg.Archive.ActiveSnapshots {
		t.Fatalf("unexpected environment overrides: %+v %+v", cfg.RoomDefaults, cfg.Archive)
	}
}

func TestCursorIdleTimeoutSettings(t *testing.T) {
	const key = "room_defaults.presence.cursor_idle_timeout"
	cfg, err := Load(writeConfig(t, "[room_defaults.presence]\ncursor_idle_timeout = \"8s\""))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RoomDefaults.Presence.CursorIdleTimeout != 8*time.Second {
		t.Fatalf("TOML cursor timeout: %v", cfg.RoomDefaults.Presence.CursorIdleTimeout)
	}
	override, err := cfg.ResolveSettings(settings.Overrides{key: json.RawMessage("2500")})
	if err != nil || override.RoomDefaults.Presence.CursorIdleTimeout != 2500*time.Millisecond || override.Sources[key] != sourceAdmin {
		t.Fatalf("database cursor timeout override: %+v, %v", override, err)
	}
	if _, err := cfg.ResolveSettings(settings.Overrides{key: json.RawMessage("0")}); err == nil {
		t.Fatal("accepted a zero cursor idle timeout")
	}
}

func TestTimelineAndSessionConfiguration(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("POTAMPAD_ROOM_DEFAULTS_ANALYTICS_EDITS_BUCKET_SECONDS", "30")
	t.Setenv("POTAMPAD_CONTEXT_TRACKING_ENABLED", "true")
	t.Setenv("POTAMPAD_ROOM_DEFAULTS_SESSION_TTL", "72h")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RoomDefaults.Analytics.EditsBucketSeconds != 30 || !cfg.RoomDefaults.ContextTrackingEnabled ||
		cfg.RoomDefaults.EffectiveSessionTTL() != 72*time.Hour {
		t.Fatalf("configuration was not projected onto room policy: %+v", cfg.RoomDefaults)
	}
	t.Setenv("POTAMPAD_ROOM_DEFAULTS_ANALYTICS_TIMELINE_MAJOR_TICK_SECONDS", "601")
	if _, err := Load(""); err == nil {
		t.Fatal("nonmultiple timeline tick was accepted")
	}
	t.Setenv("POTAMPAD_ROOM_DEFAULTS_ANALYTICS_TIMELINE_MAJOR_TICK_SECONDS", "600")
	t.Setenv("POTAMPAD_ROOM_DEFAULTS_SESSION_TTL", "0s")
	if _, err := Load(""); err == nil {
		t.Fatal("explicit zero session TTL was accepted")
	}
}

func TestPublicURLRequiresHTTPSOutsideLoopback(t *testing.T) {
	isolateEnv(t)
	for _, origin := range []string{"http://localhost:8080", "http://127.0.0.1:8080", "http://[::1]:8080", "https://pad.example"} {
		if _, err := Load(writeConfig(t, "[server]\npublic_url = '"+origin+"'")); err != nil {
			t.Errorf("rejected %s: %v", origin, err)
		}
	}
	for _, origin := range []string{"http://pad.example", "http://192.168.10.2:8080", "http://localhost.example"} {
		if _, err := Load(writeConfig(t, "[server]\npublic_url = '"+origin+"'")); err == nil {
			t.Errorf("accepted insecure public origin %s", origin)
		}
	}
}

func TestAllowInsecureHTTP(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	cfg, err := Load("")
	if err != nil || cfg.Server.AllowInsecureHTTP {
		t.Fatalf("default insecure HTTP flag: %v, %v", cfg.Server.AllowInsecureHTTP, err)
	}
	const lan = "[server]\npublic_url = 'http://192.168.10.2:8080'\n"
	cfg, err = Load(writeConfig(t, lan+"allow_insecure_http = true"))
	if err != nil || !cfg.Server.AllowInsecureHTTP {
		t.Fatalf("explicit HTTP opt-in: %v, %v", cfg.Server.AllowInsecureHTTP, err)
	}
	t.Setenv("POTAMPAD_SERVER_ALLOW_INSECURE_HTTP", "true")
	cfg, err = Load(writeConfig(t, lan))
	if err != nil || !cfg.Server.AllowInsecureHTTP {
		t.Fatalf("environment HTTP opt-in: %v, %v", cfg.Server.AllowInsecureHTTP, err)
	}
	if _, err := Load(writeConfig(t, lan+"allow_insecure_http = false")); err == nil {
		t.Fatal("explicit TOML false must override environment opt-in")
	}
	if _, err := Load(writeConfig(t, "[server]\npublic_url = 'http://192.168.10.2:8080/path'")); err == nil {
		t.Fatal("HTTP opt-in accepted an invalid origin")
	}
}

func TestInvalidSources(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	for _, invalid := range []string{
		"[room_defaults]\nmax_participants = 0",
		"[server]\npublic_url = 'file:///tmp/pad'",
		"[server]\npublic_url = 'https://example.test/other'",
		"[room_defaults]\nsync = false",
		"[room_defaults.sync]\nunknown = 1",
		"[room_defaults]\nmax_participants = 1.5",
		"[room_defaults]\ndefault_language = ''",
		"[alias]\nallow_custom = 'false'",
	} {
		if _, err := Load(writeConfig(t, invalid)); err == nil {
			t.Errorf("accepted invalid TOML: %q", invalid)
		}
	}
	t.Setenv("POTAMPAD_METRICS_ENABLED", "")
	if _, err := Load(""); err == nil {
		t.Fatal("an explicitly empty boolean from env was ignored")
	}
}

func TestSecretSources(t *testing.T) {
	isolateEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "dsn")
	if err := os.WriteFile(path, []byte("toml-dsn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POTAMPAD_DATABASE_DSN", "env-dsn")
	t.Setenv("POTAMPAD_ADMIN_TOKEN", "env-token")
	cfg, err := Load(writeConfig(t, "[database]\ndriver = 'postgres'\ndsn_file = '"+path+"'\n[admin]\ntoken='toml-token'"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.DSN != "toml-dsn" || cfg.Admin.Token != "toml-token" {
		t.Fatal("secret sources did not follow TOML precedence")
	}
	if _, err := Load(writeConfig(t, "[database]\ndsn = 'both'\ndsn_file = 'both'")); err == nil {
		t.Fatal("accepted conflicting TOML secrets")
	}
	t.Setenv("POTAMPAD_DATABASE_DSN_FILE", path)
	if _, err := Load(writeConfig(t, "")); err == nil {
		t.Fatal("accepted conflicting environment secrets")
	}
}

func writeConfig(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBadConfig(t *testing.T) {
	isolateEnv(t)
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[unknown]\nkey=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("unknown field accepted")
	}
}

// Tests must not use the devcontainer database or inherited room settings.
func isolateEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "POTAMPAD_") {
			t.Setenv(key, "")
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestMetricsPath(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	cfg, err := Load("")
	if err != nil || cfg.Metrics.Endpoint() != DefaultMetricsPath || !cfg.Metrics.Enabled {
		t.Fatalf("default metrics configuration: %+v, %v", cfg.Metrics, err)
	}

	t.Setenv("POTAMPAD_METRICS_PATH", "/internal/scrape")
	cfg, err = Load("")
	if err != nil || cfg.Metrics.Endpoint() != "/internal/scrape" {
		t.Fatalf("environment metrics configuration: %+v, %v", cfg.Metrics, err)
	}
	cfg, err = Load(writeConfig(t, "[metrics]\npath='/metrics/dadasd'"))
	if err != nil || cfg.Metrics.Endpoint() != "/metrics/dadasd" {
		t.Fatalf("TOML metrics configuration: %+v, %v", cfg.Metrics, err)
	}

	for _, invalid := range []string{"", "/", "//example.test/path", "metrics", "/metrics/", "/metrics/../other", "/metrics/:tenant", "/metrics/*all", "/metrics?x=1", "/metrics/%2F", "/healthz", "/readyz", "/api/v1/capabilities", "/r/example", "/index.html"} {
		if _, err := Load(writeConfig(t, "[metrics]\npath='"+invalid+"'")); err == nil {
			t.Errorf("accepted invalid metrics path %q", invalid)
		}
	}
}

func TestMetricsHistory(t *testing.T) {
	isolateEnv(t)
	cfg, err := Load(writeConfig(t, ""))
	if err != nil || !cfg.Metrics.History.Enabled || cfg.Metrics.History.SampleInterval != 5*time.Second || cfg.Metrics.History.Retention != 6*time.Hour || cfg.Metrics.History.MaxMemoryBytes != 3_000_000 {
		t.Fatalf("default history %+v: %v", cfg.Metrics.History, err)
	}
	for _, tc := range []struct {
		size string
		want int
	}{{"10Kb", 10000}, {"256 KB", 256000}, {"3MiB", 3 * 1024 * 1024}, {"1Gb", 1_000_000_000}, {"42", 42}} {
		cfg, err = Load(writeConfig(t, "[metrics.history]\nmax_memory = \""+tc.size+"\""))
		if err != nil || cfg.Metrics.History.MaxMemoryBytes != tc.want {
			t.Fatalf("%s: %v, %v", tc.size, cfg.Metrics.History, err)
		}
	}
	for _, value := range []string{`max_memory = "0"`, `max_memory = "-5MB"`, `max_memory = "7XYZ"`, `max_memory = "99999999999999999999GB"`, `sample_interval = "0s"`, `sample_interval = "10m"`, `retention = "1s"`} {
		if _, err := Load(writeConfig(t, "[metrics.history]\n"+value)); err == nil {
			t.Fatalf("accepted %s", value)
		}
	}
	t.Setenv("POTAMPAD_METRICS_HISTORY_MAX_MEMORY", "1MiB")
	t.Setenv("POTAMPAD_METRICS_HISTORY_ENABLED", "false")
	cfg, err = Load(writeConfig(t, ""))
	if err != nil || cfg.Metrics.History.Enabled || cfg.Metrics.History.MaxMemoryBytes != 1024*1024 {
		t.Fatalf("environment: %+v %v", cfg.Metrics.History, err)
	}
}

func TestReadinessVerboseConfig(t *testing.T) {
	isolateEnv(t)
	cfg, err := Load(writeConfig(t, ""))
	if err != nil || cfg.Server.ReadinessVerbose {
		t.Fatalf("default: %v", err)
	}
	t.Setenv("POTAMPAD_SERVER_READINESS_VERBOSE", "true")
	cfg, err = Load(writeConfig(t, ""))
	if err != nil || !cfg.Server.ReadinessVerbose {
		t.Fatalf("env: %v", err)
	}
	cfg, err = Load(writeConfig(t, "[server]\nreadiness_verbose=false"))
	if err != nil || cfg.Server.ReadinessVerbose {
		t.Fatalf("TOML precedence: %v", err)
	}
	t.Setenv("POTAMPAD_SERVER_READINESS_VERBOSE", "false")
	cfg, err = Load(writeConfig(t, "[server]\nreadiness_verbose=true"))
	if err != nil || !cfg.Server.ReadinessVerbose {
		t.Fatalf("TOML: %v", err)
	}
}
