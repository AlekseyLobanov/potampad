package storage

import (
	"context"
	"path/filepath"
	"testing"

	"example.com/potampad/backend/internal/config"
)

func TestSQLiteMigrations(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, config.Database{Driver: "sqlite", SQLitePath: filepath.Join(t.TempDir(), "test.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	for range 2 {
		if err := Migrate(ctx, db, "sqlite"); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM rooms").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	var fk int
	if err := db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatal(fk, err)
	}
}
