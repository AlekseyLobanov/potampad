package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestEnvironment(t *testing.T) {
	isolateEnv(t)
	t.Setenv("POTAMPAD_DATABASE_DRIVER", "postgres")
	t.Setenv("POTAMPAD_DATABASE_DSN", "postgres://example")
	t.Setenv("POTAMPAD_ROOM_DEFAULTS_SYNC_BATCH_INTERVAL", "500ms")
	cfg, err := Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.DSN != "postgres://example" || cfg.RoomDefaults.Sync.BatchInterval != 500*time.Millisecond {
		t.Fatal("environment ignored")
	}
	t.Setenv("POTAMPAD_DATABASE_DSN_FILE", "example")
	if _, err := Load("../../config.example.toml"); err == nil {
		t.Fatal("expected secret conflict")
	}
}

func TestSecretFile(t *testing.T) {
	isolateEnv(t)
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	value, err := resolveDSN(path)
	if err != nil || value != "abc" {
		t.Fatal("file resolution failed", err)
	}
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
