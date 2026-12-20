package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/fx"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "test.db")
	cfg.Database.AutoMigrate = true
	db, err := storage.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	a := fx.New(serverComponents(), fx.Supply(cfg, zap.NewNop(), db), fx.NopLogger)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDeadlineSweepLogsPersistentFailureOnce(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "unmigrated.db")
	db := openTestDatabase(t, cfg)
	core, logs := observer.New(zap.InfoLevel)
	logger := zap.New(core)
	store := storage.NewRooms(cfg.Database.Driver, logger, db)
	stop, done := make(chan struct{}), make(chan struct{})
	go sweepHistory(t.Context(), store, realtime.NewHub(), logger, stop, done)
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	warnings := func() int { return logs.FilterMessage("room deadline sweep failed").Len() }
	waitForLog(t, func() bool { return warnings() != 0 })
	time.Sleep(3 * historySweepInterval)
	if count := warnings(); count != 1 {
		t.Fatalf("expected one warning for a persistent failure, got %d", count)
	}
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	waitForLog(t, func() bool { return logs.FilterMessage("room deadline sweep recovered").Len() == 1 })
}

func waitForLog(t *testing.T, seen func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !seen() {
		select {
		case <-ctx.Done():
			t.Fatal("expected log was not emitted")
		case <-tick.C:
		}
	}
}
