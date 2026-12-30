package storage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/health"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestReadinessLogsTransitions(t *testing.T) {
	cfg := config.Database{Driver: "sqlite", SQLitePath: filepath.Join(t.TempDir(), "readiness.db")}
	db, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	core, logs := observer.New(zap.InfoLevel)
	ready := NewReadiness(cfg.Driver, db, zap.New(core))
	for range 3 {
		if err := ready.Check(t.Context()); !errors.Is(err, errMigrationRequired) {
			t.Fatalf("readiness without migrations: %v", err)
		}
	}
	entries := logs.FilterMessage("database not ready").All()
	if len(entries) != 1 || entries[0].ContextMap()["reason"] != "migrations_pending" {
		t.Fatalf("expected one pending migrations log, got %v", entries)
	}
	if err := Migrate(t.Context(), db, cfg.Driver); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := ready.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if got := logs.FilterMessage("database ready").Len(); got != 1 {
		t.Fatalf("expected a single ready log, got %d", got)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ready.Check(t.Context()); err == nil || logs.FilterMessage("database not ready").Len() != 2 {
		t.Fatalf("readiness did not report outage: %v", err)
	}
}

func TestReadinessUnknownMigration(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openCanonicalMigrationDB(t, driver)
			if err := Migrate(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
			ready := NewReadiness(driver, db, zap.NewNop())
			if got := ready.Diagnose(t.Context()); got.Migrations.Status != "ok" {
				t.Fatal(got)
			}
			if _, err := db.ExecContext(t.Context(), "INSERT INTO goose_db_version(version_id,is_applied) VALUES (999,true)"); err != nil {
				t.Fatal(err)
			}
			if err := CheckReady(t.Context(), db, driver); err == nil {
				t.Fatal("unknown migration accepted")
			}
			if got := ready.Diagnose(t.Context()); got.Migrations.Reason != "unknown_migrations" {
				t.Fatal(got)
			}
			if _, err := db.ExecContext(t.Context(), "INSERT INTO goose_db_version(version_id,is_applied) VALUES (999,false)"); err != nil {
				t.Fatal(err)
			}
			if err := CheckReady(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
			exerciseMigrationHistory(t, ready)
		})
	}
}

func TestReadinessReadOnlyPostgres(t *testing.T) {
	db := openCanonicalMigrationDB(t, "postgres")
	if err := Migrate(t.Context(), db, "postgres"); err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err := db.ExecContext(t.Context(), "SET default_transaction_read_only=on"); err != nil {
		t.Fatal(err)
	}
	core, logs := observer.New(zap.DebugLevel)
	logger := zap.New(core)
	ready := NewReadiness("postgres", db, logger)
	service := health.New(ready, func() bool { return true }, logger)
	defer service.BeginDrain()
	service.MarkRunning()
	if got := service.Readiness(t.Context()); got.Ready || got.Checks["database"].Status != "ok" || got.Checks["migrations"].Status != "ok" || got.Checks["database_writable"].Reason != "database_read_only" {
		t.Fatal(got)
	}
	if _, err := db.ExecContext(t.Context(), "SET default_transaction_read_only=off"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := service.Readiness(t.Context())
		if got.Ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	deadline = time.Now().Add(time.Second)
	for logs.FilterMessage("application readiness changed").Len() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	transitions := logs.FilterMessage("application readiness changed").All()
	if len(transitions) != 2 || transitions[0].ContextMap()["ready"] != false || transitions[1].ContextMap()["ready"] != true || logs.FilterMessage("database ready").Len() != 1 {
		t.Fatal(transitions)
	}
}

func TestReadinessPoolRecovery(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openCanonicalMigrationDB(t, driver)
			if err := Migrate(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
			ready := NewReadiness(driver, db, zap.NewNop())
			db.SetMaxOpenConns(1)
			conn, err := db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			result := ready.Diagnose(ctx)
			cancel()
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
			if result.Database.Reason != "timeout" || result.Migrations.Reason != "database_unavailable" || result.Writable.Status != "skipped" {
				t.Fatal(result)
			}
			if got := ready.Diagnose(t.Context()); got.Database.Status != "ok" || got.Migrations.Status != "ok" {
				t.Fatal(got)
			}
		})
	}
}

func exerciseMigrationHistory(t *testing.T, ready *Readiness) {
	t.Helper()
	ctx := t.Context()
	db := ready.db
	version := ready.sources[len(ready.sources)/2].Version
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO goose_db_version(version_id,is_applied) VALUES (0,true)")
	exec("INSERT INTO goose_db_version(version_id,is_applied) VALUES ($1,false)", version)
	if got := ready.Diagnose(ctx); got.Migrations.Reason != "migrations_pending" {
		t.Fatal(got)
	}
	exec("INSERT INTO goose_db_version(version_id,is_applied) VALUES (999,true)")
	if got := ready.Diagnose(ctx); got.Migrations.Reason != "unknown_migrations" {
		t.Fatal(got)
	}
	exec("INSERT INTO goose_db_version(version_id,is_applied) VALUES ($1,true)", version)
	if err := CheckArchiveCompactionReady(ctx, db, ready.driver); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO goose_db_version(version_id,is_applied) VALUES (999,false)")
	if got := ready.Diagnose(ctx); got.Migrations.Status != "ok" {
		t.Fatal(got)
	}
	exec("ALTER TABLE goose_db_version RENAME COLUMN is_applied TO broken")
	if got := ready.Diagnose(ctx); got.Migrations.Reason != "migration_check_failed" {
		t.Fatal(got)
	}
	exec("ALTER TABLE goose_db_version RENAME COLUMN broken TO is_applied")
	if got := ready.Diagnose(ctx); got.Migrations.Status != "ok" {
		t.Fatal(got)
	}
}
