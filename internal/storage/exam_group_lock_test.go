package storage

import (
	"context"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
)

func TestExamGroupSharedWriteLocks(t *testing.T) {
	f := newOperationFixture(t, "postgres")
	first, second := f.room(t, nil), f.room(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	left, err := f.store.beginWrite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = left.Rollback() }()
	if _, err := f.store.roomForWrite(ctx, left, first.Alias); err != nil {
		t.Fatal(err)
	}
	right, err := f.store.beginWrite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = right.Rollback() }()
	if _, err := f.store.roomForWrite(ctx, right, second.Alias); err != nil {
		t.Fatalf("independent room could not acquire its write lock: %v", err)
	}
	manager := make(chan error, 1)
	go func() {
		tx, err := f.store.beginWrite(ctx)
		if err == nil {
			defer func() { _ = tx.Rollback() }()
			err = f.store.lockManagedGroup(ctx, tx, f.group.ID, time.Now())
			if err == nil {
				err = tx.Commit()
			}
		}
		manager <- err
	}()
	waitOperationLock(t, f.store, left)
	// Join and close may freeze group files after the group/room locks.
	// A queued administrative exclusive lock must not deadlock this update.
	if _, err := left.ExecContext(ctx, "UPDATE room_groups SET files_frozen_at=COALESCE(files_frozen_at,$2) WHERE id=$1", f.group.ID, f.store.timestamp(time.Now())); err != nil {
		t.Fatalf("freeze while group management waits: %v", err)
	}
	if err := left.Commit(); err != nil {
		t.Fatal(err)
	}
	waitOperationLock(t, f.store, right)
	if err := right.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-manager; err != nil {
		t.Fatal(err)
	}
}

func TestExamGroupConcurrentJoinAndClose(t *testing.T) {
	f := newOperationFixture(t, "postgres")
	rooms := []ManagedRoom{f.room(t, nil), f.room(t, nil)}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	joined := make(chan error, len(rooms))
	for _, room := range rooms {
		go func() {
			_, err := f.store.Join(ctx, seatJoin(room, room.ID))
			joined <- err
		}()
	}
	for range rooms {
		if err := <-joined; err != nil {
			t.Fatal(err)
		}
	}
	closed := make(chan error, len(rooms))
	for _, room := range rooms {
		go func() {
			_, _, err := f.store.CloseManagedRoom(ctx, f.actor, room.ID)
			closed <- err
		}()
	}
	for range rooms {
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
	}
	for _, room := range rooms {
		var state string
		var seats int
		if err := f.store.db.QueryRowContext(ctx, "SELECT status FROM rooms WHERE id=$1", room.ID).Scan(&state); err != nil || state != string(access.ClosedStatus) {
			t.Fatalf("room status %s: %v", state, err)
		}
		if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM room_admissions WHERE room_id=$1", room.ID).Scan(&seats); err != nil || seats != 1 {
			t.Fatalf("seats %d: %v", seats, err)
		}
	}
	var frozen *timestampValue
	if err := f.store.db.QueryRowContext(ctx, "SELECT files_frozen_at FROM room_groups WHERE id=$1", f.group.ID).Scan(&frozen); err != nil || frozen == nil {
		t.Fatalf("group file freeze %v: %v", frozen, err)
	}
}
