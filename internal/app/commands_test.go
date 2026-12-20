package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestCanceledMigrationWaitsForCleanup(t *testing.T) {
	path, _ := commandTestConfig(t, "127.0.0.1:0")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	started := make(chan struct{})
	unwind := make(chan struct{})
	release := sync.OnceFunc(func() { close(unwind) })
	defer release()
	result := make(chan error, 1)
	go func() {
		result <- runMigration(ctx, path, func(ctx context.Context, db *sql.DB, _ string) error {
			close(started)
			<-ctx.Done()
			<-unwind
			if err := db.PingContext(context.WithoutCancel(ctx)); err != nil {
				return fmt.Errorf("migration cleanup needs the database: %w", err)
			}
			return ctx.Err()
		})
	}()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("migration failed to start: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("migration did not start")
	}

	cancel()
	select {
	case err := <-result:
		t.Fatalf("command returned before migration cleanup: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("migration result: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("migration did not finish")
	}
}
