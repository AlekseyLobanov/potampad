package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/fx"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestClassroomOperationsStartup(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) { checkOperationStartup(t, enabled) })
	}
}

func checkOperationStartup(t *testing.T, enabled bool) {
	t.Helper()
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "operations.db")
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Admin.Token = ""
	if enabled {
		cfg.Admin.Token = "synthetic-admin"
	}
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	store := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), actor, "019b3f00-0000-7000-8000-000000000061", storage.GroupInput{Title: "Exam"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateManagedRoom(t.Context(), actor, "019b3f00-0000-7000-8000-000000000062", storage.ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()}); err != nil {
		t.Fatal(err)
	}
	op, err := store.StartGroupAction(t.Context(), actor, group.ID, "019b3f00-0000-7000-8000-000000000063", storage.GroupAction{Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	app := fx.New(fx.Invoke(registerOperations), fx.Supply(cfg, store, zap.NewNop()), fx.NopLogger)
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := app.Stop(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	waitForLog(t, func() bool {
		got, err := store.ReadOperation(t.Context(), op.ID, 50, "")
		return err == nil && got.FinishedAt != nil
	})
	got, err := store.ReadOperation(t.Context(), op.ID, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	want := "failed"
	if enabled {
		want = "completed"
	}
	if got.State != want {
		t.Fatalf("authorityenabled=%v state%s", enabled, got.State)
	}
}

func TestClassroomOperationsPersistentFailure(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "unmigrated.db")
	db := openTestDatabase(t, cfg)
	core, logs := observer.New(zap.WarnLevel)
	store := storage.NewRooms(cfg.Database.Driver, zap.New(core), db)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go runOperations(ctx, store, storage.NewOperations(store, func() bool { return true }), zap.New(core), done)
	waitForLog(t, func() bool { return logs.Len() > 0 })
	time.Sleep(2 * roomSweepInterval)
	cancel()
	<-done
	if logs.Len() != 1 {
		t.Fatalf("unbounded warnings: %d", logs.Len())
	}
	if err := applyPendingOperations(context.Background(), store, storage.NewOperations(store, nil)); err == nil {
		t.Fatal("database failure hidden")
	}
}

func operationSchedulerFixture(t *testing.T) (*storage.Rooms, storage.RoomGroup, *sql.DB) {
	t.Helper()
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "scheduler.db")
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	store := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), actor, "019b3f00-0000-7000-8000-000000000081", storage.GroupInput{Title: "Fair backlog"})
	if err != nil {
		t.Fatal(err)
	}
	return store, group, db
}

func TestClassroomOperationsSchedulerFairness(t *testing.T) {
	store, group, db := operationSchedulerFixture(t)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	limit := int64(10000)
	delta := int64(1000)
	if _, err := store.CreateManagedRoom(t.Context(), actor, "019b3f00-0000-7000-8000-000000000082", storage.ManagedRoomInput{GroupID: &group.ID, TimeLimitMS: &limit, Policy: settings.DefaultPolicy()}); err != nil {
		t.Fatal(err)
	}
	for i := range 129 {
		key := fmt.Sprintf("019b3f00-0000-7000-8000-%012d", i+100)
		if _, err := store.StartGroupAction(t.Context(), actor, group.ID, key, storage.GroupAction{Action: "extend", DeltaMS: &delta}); err != nil {
			t.Fatal(err)
		}
	}
	// Deliberately malformed persisted jobs reproduce a permanently failing head.
	if _, err := db.ExecContext(t.Context(), `UPDATE operations SET action_json='{' WHERE id IN (SELECT id FROM operations WHERE kind='group_action' ORDER BY created_at,id LIMIT 128)`); err != nil {
		t.Fatal(err)
	}
	var healthy string
	if err := db.QueryRowContext(t.Context(), `SELECT id FROM operations WHERE kind='group_action' AND action_json<>'{'`).Scan(&healthy); err != nil {
		t.Fatal(err)
	}
	if err := applyPendingOperations(t.Context(), store, storage.NewOperations(store, func() bool { return true })); err == nil {
		t.Fatal("malformed job errors hidden")
	}
	got, err := store.ReadOperation(t.Context(), healthy, 50, "")
	if err != nil || got.State != "completed" {
		t.Fatalf("job129 starved %+v %v", got, err)
	}
}

func TestClassroomOperationsSchedulerDrainsAndCancels(t *testing.T) {
	store, group, _ := operationSchedulerFixture(t)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	for i := range 100 {
		key := fmt.Sprintf("019b3f00-0000-7000-8000-%012d", i+500)
		if _, err := store.CreateManagedRoom(t.Context(), actor, key, storage.ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()}); err != nil {
			t.Fatal(err)
		}
	}
	op, err := store.StartGroupAction(t.Context(), actor, group.ID, "019b3f00-0000-7000-8000-000000000701", storage.GroupAction{Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go runOperations(ctx, store, storage.NewOperations(store, func() bool { return true }), zap.NewNop(), done)
	defer func() { cancel(); <-done }()
	// The old one-item-per-250ms scheduler needs about 25s for this backlog.
	// Allow for a slow race-enabled CI runner and avoid reading large pages repeatedly.
	waitCtx, stopWaiting := context.WithTimeout(t.Context(), 15*time.Second)
	defer stopWaiting()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		read, err := store.ReadOperation(waitCtx, op.ID, 1, "")
		if err == nil && read.State == "completed" {
			break
		}
		select {
		case <-waitCtx.Done():
			t.Fatalf("scheduler did not drain backlog: state=%q counters=%+v read error=%v", read.State, read.Counters, err)
		case <-tick.C:
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduler did not promptly cancel")
	}
}

func TestClassroomOperationsSchedulerCancelsDuringItem(t *testing.T) {
	store, group, _ := operationSchedulerFixture(t)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	if _, err := store.CreateManagedRoom(t.Context(), actor, "019b3f00-0000-7000-8000-000000000711", storage.ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()}); err != nil {
		t.Fatal(err)
	}
	op, err := store.StartGroupAction(t.Context(), actor, group.ID, "019b3f00-0000-7000-8000-000000000712", storage.GroupAction{Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checked := false
	worker := storage.NewOperations(store, func() bool { checked = true; cancel(); return true })
	_, err = drainOperationCycle(ctx, store, worker)
	if !checked || !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-item cancellation lost: checked%v %v", checked, err)
	}
	read, err := store.ReadOperation(t.Context(), op.ID, 50, "")
	if err != nil || read.Counters.Pending != 1 {
		t.Fatalf("canceled item committed: %+v %v", read, err)
	}
}
