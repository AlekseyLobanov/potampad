package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestClassroomOperations(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkTemporalOperations(t, driver) })
	}
}

func checkTemporalOperations(t *testing.T, driver string) {
	t.Helper()
	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	now := time.Now().UTC().Truncate(time.Microsecond)
	store.now = func() time.Time { return now }
	actor := Principal{Kind: PrincipalAdmin}
	start := now.Add(-time.Minute)
	begin := start.Add(-time.Minute)
	end := now.Add(time.Hour)
	limit := int64(120000)
	room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(now), ManagedRoomInput{BeginAt: &begin, EndAt: &end, TimeLimitMS: &limit, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "UPDATE rooms SET interview_started_at=$2 WHERE id=$1", room.ID, store.timestamp(start)); err != nil {
		t.Fatal(err)
	}
	t.Run("started-begin-conflict", func(t *testing.T) {
		moved := begin.Add(time.Second)
		_, err := store.PatchManagedRoom(t.Context(), actor, room.ID, ManagedRoomPatch{ExpectedVersion: 1, BeginAt: OptionalTime{Set: true, Value: &moved}})
		if err == nil || err.Error() != "room begin is locked" {
			t.Fatalf("begin conflict: %v", err)
		}
	})
	t.Run("audited-limit-and-version", func(t *testing.T) {
		next := int64(180000)
		got, err := store.PatchManagedRoom(t.Context(), actor, room.ID, ManagedRoomPatch{ExpectedVersion: 1, TimeLimitMS: OptionalInt64{Set: true, Value: &next}})
		if err != nil || got.Version != 2 {
			t.Fatalf("patch %+v %v", got, err)
		}
		tx, err := store.beginRead(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		e, err := readExam(t.Context(), tx, room.ID)
		_ = tx.Rollback()
		if err != nil || e.deadline == nil || !e.deadline.Equal(start.Add(3*time.Minute)) {
			t.Fatalf("deadline %+v %v", e, err)
		}
		var audits int
		if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM management_audit WHERE room_id=$1 AND action='room.time_changed' AND before_state IS NOT NULL AND after_state IS NOT NULL", room.ID).Scan(&audits); err != nil || audits != 1 {
			t.Fatalf("audits %d %v", audits, err)
		}
		_, err = store.PatchManagedRoom(t.Context(), actor, room.ID, ManagedRoomPatch{ExpectedVersion: 1, TimeLimitMS: OptionalInt64{Set: true, Value: &next}})
		if !errors.Is(err, ErrClassroomVersion) {
			t.Fatalf("version conflict %v", err)
		}
	})
	t.Run("expiry-wins", func(t *testing.T) {
		now = start.Add(3 * time.Minute)
		next := int64(240000)
		_, err := store.PatchManagedRoom(t.Context(), actor, room.ID, ManagedRoomPatch{ExpectedVersion: 2, TimeLimitMS: OptionalInt64{Set: true, Value: &next}})
		if !errors.Is(err, access.ErrRoomClosed) {
			t.Fatalf("expired %v", err)
		}
		var status string
		if err := db.QueryRowContext(t.Context(), "SELECT status FROM rooms WHERE id=$1", room.ID).Scan(&status); err != nil || status != "closed" {
			t.Fatalf("durable closure %s %v", status, err)
		}
	})
}

func TestClassroomOperationsRestart(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomOperationsRestart(t, driver) })
	}
}

func checkClassroomOperationsRestart(t *testing.T, driver string) {
	t.Helper()

	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	actor := Principal{Kind: PrincipalAdmin}
	now := time.Now().UTC()
	group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(now), GroupInput{Title: "Exam"})
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(10000)
	room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, TimeLimitMS: &limit, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	delta := int64(1000)
	action := GroupAction{Action: "extend", DeltaMS: &delta}
	key := newUUID(time.Now())
	op, err := store.StartGroupAction(t.Context(), actor, group.ID, key, action)
	if err != nil {
		t.Fatal(err)
	}
	late, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, TimeLimitMS: &limit, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	worker := NewOperations(store, func() bool { return true })
	applied, err := worker.ApplyNext(t.Context(), op.ID)
	if err != nil || !applied {
		t.Fatalf("apply %v %v", applied, err)
	}
	restarted := NewOperations(NewRooms(driver, zap.NewNop(), db), func() bool { return true })
	if applied, err := restarted.ApplyNext(t.Context(), op.ID); err != nil || applied {
		t.Fatalf("restart repeated %v %v", applied, err)
	}
	retry, err := store.StartGroupAction(t.Context(), actor, group.ID, key, action)
	if err != nil || retry.ID != op.ID {
		t.Fatalf("replay %+v %v", retry, err)
	}
	read, err := store.ReadOperation(t.Context(), op.ID, 50, "")
	if err != nil || read.Counters.Succeeded != 1 || read.Counters.Total != 1 {
		t.Fatalf("outcome %+v %v", read, err)
	}
	for id, want := range map[string]int64{room.ID: 11000, late.ID: 10000} {
		var got int64
		if err := db.QueryRowContext(t.Context(), "SELECT time_limit_ms FROM room_extensions WHERE room_id=$1", id).Scan(&got); err != nil || got != want {
			t.Fatalf("limit %d want%d: %v", got, want, err)
		}
	}
}

func TestClassroomOperationsRevocation(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomOperationsRevocation(t, driver) })
	}
}

func checkClassroomOperationsRevocation(t *testing.T, driver string) {
	t.Helper()

	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	admin := Principal{Kind: PrincipalAdmin}
	now := time.Now().UTC()
	token, raw, err := store.CreateAPIToken(t.Context(), "batch", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	actor, err := store.AuthenticateAPI(t.Context(), raw, now)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithManagementCredential(t.Context(), raw)
	group, err := store.CreateRoomGroup(ctx, actor, newUUID(now), GroupInput{Title: "Exam"})
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(10000)
	for range 3 {
		if _, err := store.CreateManagedRoom(t.Context(), admin, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, TimeLimitMS: &limit, Policy: settings.DefaultPolicy()}); err != nil {
			t.Fatal(err)
		}
	}
	delta := int64(1000)
	op, err := store.StartGroupAction(ctx, actor, group.ID, newUUID(time.Now()), GroupAction{Action: "extend", DeltaMS: &delta})
	if err != nil {
		t.Fatal(err)
	}
	worker := NewOperations(store, func() bool { return true })
	if applied, err := worker.ApplyNext(t.Context(), op.ID); err != nil || !applied {
		t.Fatalf("first %v %v", applied, err)
	}
	disabled := true
	if err := store.ChangeAPIToken(t.Context(), token.ID, &disabled, time.Now()); err != nil {
		t.Fatal(err)
	}
	if applied, err := worker.ApplyNext(t.Context(), op.ID); err != nil || !applied {
		t.Fatalf("stop %v %v", applied, err)
	}
	got, err := store.ReadOperation(t.Context(), op.ID, 1, "")
	if err != nil || got.State != "failed" || got.Counters.Succeeded != 1 || got.Counters.Stopped != 2 || got.NextCursor == nil {
		t.Fatalf("outcome %+v %v", got, err)
	}
	disabled = false
	if err := store.ChangeAPIToken(t.Context(), token.ID, &disabled, time.Now()); err != nil {
		t.Fatal(err)
	}
	if applied, err := worker.ApplyNext(t.Context(), op.ID); err != nil || applied {
		t.Fatalf("resurrected %v %v", applied, err)
	}
}
