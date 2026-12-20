package storage

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"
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
