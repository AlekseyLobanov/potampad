package app

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaintenanceCommands(t *testing.T) {
	path, database := commandTestConfig(t, "127.0.0.1:0")
	var out bytes.Buffer
	ctx := t.Context()
	if err := Validate(ctx, path, &out); err != nil || out.String() != "configuration valid\n" {
		t.Fatalf("configuration validation: %q, %v", out.String(), err)
	}
	if _, err := os.Stat(database); !os.IsNotExist(err) {
		t.Fatalf("validation must leave storage unopened: %v", err)
	}
	assertMigrationStatus(t, path, "pending")
	if err := Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	assertMigrationStatus(t, path, "applied")
}

func assertMigrationStatus(t *testing.T, path, want string) {
	t.Helper()
	var out bytes.Buffer
	if err := MigrationStatus(t.Context(), path, &out); err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if !strings.HasSuffix(line, " "+want) {
			t.Fatalf("migration status %q should be %s", line, want)
		}
	}
}

func TestServeBindFailure(t *testing.T) {
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	path, _ := commandTestConfig(t, listener.Addr().String())
	if err := Serve(t.Context(), path); err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("serve on a busy address: %v", err)
	}
}

func commandTestConfig(t *testing.T, listen string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "server.toml")
	database := filepath.Join(dir, "test.db")
	config := fmt.Sprintf(`
[server]
listen = %q

[database]
driver = "sqlite"
sqlite_path = %q

[[logging.outputs]]
format = "json"
level = "error"
path = %q
`, listen, database, filepath.Join(dir, "server.log"))
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, database
}

func TestCommandStopAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	path, _ := commandTestConfig(t, "127.0.0.1:0")
	cancel()
	if err := Serve(ctx, path); err == nil {
		t.Fatal("canceled startup succeeded")
	}
}
