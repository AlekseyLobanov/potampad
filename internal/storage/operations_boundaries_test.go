package storage

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
)

func waitOperationLock(t *testing.T, store *Rooms, holder *sql.Tx) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var pid int
	if store.driver != "sqlite" {
		if err := holder.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
			t.Fatal(err)
		}
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if store.driver == "sqlite" {
			if store.db.Stats().InUse >= 2 {
				return
			}
		} else {
			var count int
			if err := holder.QueryRowContext(ctx, "SELECT COUNT(*) FROM pg_locks WHERE NOT granted AND $1=ANY(pg_blocking_pids(pid))", pid).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count > 0 {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("worker never waited on held write lock")
		case <-ticker.C:
		}
	}
}

func TestClassroomOperationsPostLockExpiry(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, kind := range []string{"patch", "worker"} {
				t.Run(kind, func(t *testing.T) { checkOperationPostLockExpiry(t, driver, kind) })
			}
		})
	}
}

func checkOperationPostLockExpiry(t *testing.T, driver, kind string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	limit := int64(10000)
	room := f.room(t, &limit)
	delta := int64(1000)
	op := f.start(t, GroupAction{Action: operationExtend, DeltaMS: &delta})
	deadline := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	if _, err := f.store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, f.store.timestamp(deadline)); err != nil {
		t.Fatal(err)
	}
	var nanos atomic.Int64
	var samples atomic.Int32
	nanos.Store(deadline.Add(-time.Microsecond).UnixNano())
	f.store.now = func() time.Time { samples.Add(1); return time.Unix(0, nanos.Load()).UTC() }
	holder, err := f.store.beginWrite(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if err := f.store.lockManagedGroup(t.Context(), holder, f.group.ID, deadline.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		if kind == "patch" {
			next := limit + delta
			_, err := f.store.PatchManagedRoom(t.Context(), f.actor, room.ID, ManagedRoomPatch{ExpectedVersion: 1, TimeLimitMS: OptionalInt64{Set: true, Value: &next}})
			result <- err
		} else {
			_, err := f.worker.ApplyNext(t.Context(), op.ID)
			result <- err
		}
	}()
	waitOperationLock(t, f.store, holder)
	if samples.Load() != 0 {
		t.Fatal("decision clock sampled before group/room write locks")
	}
	nanos.Store(deadline.UnixNano())
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	err = <-result
	if kind == "patch" && !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("expiry precedence: %v", err)
	}
	if kind == "worker" && err != nil {
		t.Fatal(err)
	}
	if samples.Load() != 1 {
		t.Fatalf("decision sampled%d instants", samples.Load())
	}
	var status string
	if err := f.store.db.QueryRowContext(t.Context(), "SELECT status FROM rooms WHERE id=$1", room.ID).Scan(&status); err != nil || status != "closed" {
		t.Fatalf("durable expiry %s %v", status, err)
	}
}

func TestClassroomOperationsRevokeLockRace(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkOperationRevokeLockRace(t, driver) })
	}
}

func checkOperationRevokeLockRace(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	limit := int64(10000)
	f.room(t, &limit)
	f.room(t, &limit)
	token, raw, err := f.store.CreateAPIToken(t.Context(), "race", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	actor, err := f.store.AuthenticateAPI(t.Context(), raw, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	delta := int64(1000)
	op, err := f.store.StartGroupAction(WithManagementCredential(t.Context(), raw), actor, f.group.ID, newUUID(time.Now()), GroupAction{Action: operationExtend, DeltaMS: &delta})
	if err != nil {
		t.Fatal(err)
	}
	holder, err := f.store.beginWrite(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(t.Context(), "UPDATE api_tokens SET disabled_at=$2 WHERE id=$1", token.ID, f.store.timestamp(time.Now())); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := f.worker.ApplyNext(t.Context(), op.ID); result <- err }()
	waitOperationLock(t, f.store, holder)
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	got, err := f.store.ReadOperation(t.Context(), op.ID, 50, "")
	if err != nil || got.State != "failed" || got.Counters.Stopped != 2 {
		t.Fatalf("revoke race %+v %v", got, err)
	}
	var changed int
	if err := f.store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM room_extensions WHERE group_id=$1 AND time_limit_ms<>$2", f.group.ID, limit).Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("revoked mutation %d %v", changed, err)
	}
}
