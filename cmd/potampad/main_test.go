package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	isolateEnv(t)
	c := newCommand()
	var b bytes.Buffer
	c.SetOut(&b)
	c.SetArgs([]string{"version"})
	if err := c.Execute(); err != nil || b.String() == "" {
		t.Fatal(err, b.String())
	}
}
func TestConfig(t *testing.T) {
	isolateEnv(t)
	c := newCommand()
	c.SetArgs([]string{"--config", "../../config.example.toml", "config", "validate"})
	if err := c.Execute(); err != nil {
		t.Fatal(err)
	}
}
func TestMigration(t *testing.T) {
	isolateEnv(t)
	t.Setenv("POTAMPAD_DATABASE_DRIVER", "sqlite")
	t.Setenv("POTAMPAD_DATABASE_SQLITE_PATH", filepath.Join(t.TempDir(), "test.db"))
	if err := migrateUp(context.Background(), "../../config.example.toml"); err != nil {
		t.Fatal(err)
	}
}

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
