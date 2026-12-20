package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/pressly/goose/v3"
)

func TestTargetedMigrationsAndInspection(t *testing.T) {
	ctx := t.Context()
	cfg := config.Database{Driver: "sqlite", SQLitePath: filepath.Join(t.TempDir(), "check.db")}
	assertReport := func(version int64, state string) {
		t.Helper()
		report, err := InspectMigrations(ctx, cfg)
		if err != nil || report.CurrentVersion != version || report.State != state {
			t.Fatalf("want version %d and state %q, got %+v: %v", version, state, report, err)
		}
	}
	assertReport(0, "uninitialized")

	raw, err := sql.Open("sqlite", cfg.SQLitePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.ExecContext(ctx, "PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	assertReport(0, "uninitialized")
	var journal string
	if err := raw.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil || journal != "delete" {
		t.Fatalf("check changed the journal mode: %q, %v", journal, err)
	}
	var tables int
	if err := raw.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name='goose_db_version'").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("check initialized migration tracking: %d, %v", tables, err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const target = 2
	if err := MigrateTo(ctx, db, cfg.Driver, target, true); err != nil {
		t.Fatal(err)
	}
	assertReport(target, "pending")
	if err := MigrateDown(ctx, db, cfg.Driver); err != nil {
		t.Fatal(err)
	}
	assertReport(1, "pending")
	if err := MigrateTo(ctx, db, cfg.Driver, 0, true); !errors.Is(err, goose.ErrVersionNotFound) {
		t.Fatalf("up to an invalid target: %v", err)
	}
	if err := MigrateTo(ctx, db, cfg.Driver, 0, false); err != nil {
		t.Fatal(err)
	}
	assertReport(0, "uninitialized")
	const unknown = 999
	if _, err := db.ExecContext(ctx, "INSERT INTO goose_db_version(version_id, is_applied) VALUES ($1, true)", unknown); err != nil {
		t.Fatal(err)
	}
	assertReport(unknown, "unknown-migrations")
}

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
