package testdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	_ "modernc.org/sqlite"
)

func TestTemplateCopies(t *testing.T) {
	var template Template
	var calls atomic.Int32
	prepare := func(ctx context.Context, path string) error {
		calls.Add(1)
		db, err := sql.Open("sqlite", path)
		if err != nil {
			return fmt.Errorf("open SQLite template: %w", err)
		}
		_, err = db.ExecContext(ctx, "PRAGMA journal_mode=WAL; CREATE TABLE example (value TEXT); INSERT INTO example VALUES ('original')")
		return errors.Join(err, db.Close())
	}
	var wg sync.WaitGroup
	for range 4 {
		path := filepath.Join(t.TempDir(), "copy.db")
		wg.Go(func() {
			if err := template.Copy(t.Context(), path, prepare); err != nil {
				t.Error(err)
				return
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Error(err)
				return
			}
			defer db.Close()
			var value string
			if err := db.QueryRow("SELECT value FROM example").Scan(&value); err != nil || value != "original" {
				t.Errorf("value %q: %v", value, err)
				return
			}
			if _, err := db.Exec("UPDATE example SET value='changed'"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("template prepared %d times", calls.Load())
	}
}

func TestTemplateErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(context.Context, string) error
	}{
		{"prepare", func(context.Context, string) error { return errors.New("prepare failed") }},
		{"wal", func(_ context.Context, path string) error { return os.WriteFile(path+"-wal", []byte("pending"), 0o600) }},
		{"missing database", func(context.Context, string) error { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var template Template
			if err := template.Copy(t.Context(), filepath.Join(t.TempDir(), "db"), tc.prepare); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}
