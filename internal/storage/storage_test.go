package storage

import (
	"context"
	"errors"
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

func TestMigrationReadiness(t *testing.T) {
	cfg := config.Database{Driver: "sqlite", SQLitePath: filepath.Join(t.TempDir(), "status.db")}
	db, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := CheckReady(t.Context(), db, cfg.Driver); !errors.Is(err, errMigrationRequired) {
		t.Fatalf("readiness before migration: %v", err)
	}
	if err := Migrate(t.Context(), db, cfg.Driver); err != nil {
		t.Fatal(err)
	}
	if err := CheckReady(t.Context(), db, cfg.Driver); err != nil {
		t.Fatalf("readiness after migration: %v", err)
	}
	latest, err := MigrationStatuses(t.Context(), db, cfg.Driver)
	if err != nil || len(latest) == 0 {
		t.Fatalf("migration status: %+v %v", latest, err)
	}
	if _, err := db.ExecContext(t.Context(), "DELETE FROM goose_db_version WHERE version_id=$1", latest[len(latest)-1].Version); err != nil {
		t.Fatal(err)
	}
	if err := CheckReady(t.Context(), db, cfg.Driver); !errors.Is(err, errMigrationRequired) {
		t.Fatalf("readiness with missing migration: %v", err)
	}
}
