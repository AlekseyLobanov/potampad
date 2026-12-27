package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/AlekseyLobanov/potampad/internal/settings"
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

func TestClassroomDeadlineStartup(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "deadline.db")
	cfg.Database.AutoMigrate = true
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	store := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	room, err := store.CreateManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000001", storage.ManagedRoomInput{Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:04:05.000000Z")); err != nil {
		t.Fatal(err)
	}
	a := fx.New(serverComponents(), fx.Supply(cfg, zap.NewNop(), db), fx.NopLogger)
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := a.Stop(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	var status string
	if err := db.QueryRowContext(t.Context(), "SELECT status FROM rooms WHERE id=$1", room.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "closed" {
		t.Fatalf("startup left overdue room %s", status)
	}
}

func TestInsecureHTTPStartupWarning(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg, err := config.Load("../../config.example.toml")
		if err != nil {
			t.Fatal(err)
		}
		cfg.Server.Listen = "127.0.0.1:0"
		cfg.Server.PublicURL = "https://pad.example"
		cfg.Server.AllowInsecureHTTP = enabled
		cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "warning.db")
		cfg.Database.AutoMigrate = true
		db := openTestDatabase(t, cfg)
		core, logs := observer.New(zap.WarnLevel)
		a := fx.New(serverComponents(), fx.Supply(cfg, zap.New(core), db), fx.NopLogger)
		if err := a.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := a.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		warnings := logs.FilterMessage("Insecure HTTP access is enabled; HTTP requests may expose credentials and session data")
		if (warnings.Len() == 1) != enabled || warnings.Len() > 1 {
			t.Fatalf("allow_insecure_http=%v: got %d startup warnings", enabled, warnings.Len())
		}
	}
}

func TestRuntimeConfigurationMustLoadBeforeHTTP(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "uninitialized.db")
	db := openTestDatabase(t, cfg)
	core, logs := observer.New(zap.DebugLevel)
	a := fx.New(serverComponents(), fx.Supply(cfg, zap.New(core), db), fx.NopLogger)
	if err := a.Start(t.Context()); err == nil {
		t.Fatal("served without loaded security policy")
	}
	if logs.FilterMessage("HTTP listening").Len() != 0 {
		t.Fatal("started serving")
	}
	failure := logs.FilterMessage("runtime settings refresh failed").All()
	if len(failure) != 1 || failure[0].ContextMap()["stacktrace"] == "" {
		t.Fatal("startup failure missing stack trace")
	}
	if err := a.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeStartupDoesNotLeakDatabaseOverrideKeysToFx(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "private-override.db")
	db := openTestDatabase(t, cfg)
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	const marker = "private-marker-must-not-leak"
	if _, err := db.ExecContext(t.Context(), "UPDATE admin_settings SET overrides=$1 WHERE id=1", `{"`+marker+`":true}`); err != nil {
		t.Fatal(err)
	}
	core, logs := observer.New(zap.DebugLevel)
	graph := fx.New(serverComponents(), fx.Supply(cfg, zap.New(core), db), fx.WithLogger(fxLogger))
	t.Cleanup(func() { _ = graph.Stop(t.Context()) })
	err = graph.Start(t.Context())
	if err == nil {
		t.Fatal("invalid settings allowed startup")
	}
	if strings.Contains(err.Error(), marker) {
		t.Error("returned startup error exposes database setting key")
	}
	for _, entry := range logs.All() {
		raw, marshalErr := json.Marshal(entry.ContextMap())
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if strings.Contains(string(raw), marker) || strings.Contains(entry.Message, marker) {
			t.Error("Fx log exposes database setting key")
		}
	}
}
