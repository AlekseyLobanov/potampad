package storage

import (
	"slices"
	"testing"
	"time"
)

func TestGroupPurgeNotifications(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) {
			checkPurgeNotifications(t, driver)
		})
	}
}

func TestGroupPurgeFailureIsolation(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) {
			f := newOperationFixture(t, driver)
			room := f.room(t, nil)
			ctx := t.Context()
			restore := installPurgeFault(t, f.store, room.ID)
			defer restore()
			healthy, err := f.store.CreateRoomGroup(ctx, f.actor, newUUID(time.Now()), GroupInput{Title: "Healthy"})
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{f.group.ID, healthy.ID} {
				if err := f.store.DeleteManagedGroup(ctx, f.actor, id, newUUID(time.Now()), DeleteGroupInput{ConfirmID: id}); err != nil {
					t.Fatal(err)
				}
			}
			if n, err := f.store.PurgeGroups(ctx, time.Now(), nil); err == nil || n != 1 {
				t.Fatalf("failed group blocked healthy deletion %d %v", n, err)
			}
			var n int
			if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM room_groups WHERE id=$1", healthy.ID).Scan(&n); err != nil || n != 0 {
				t.Fatalf("healthy group retained %d %v", n, err)
			}
		})
	}
}

func checkPurgeNotifications(t *testing.T, driver string) {
	t.Helper()

	f := newOperationFixture(t, driver)
	room := f.room(t, nil)
	ctx := t.Context()
	var existing []bool
	notify := func(alias string) {
		if alias != room.Alias {
			t.Fatalf("unexpected alias %s", alias)
		}
		var marked bool
		if err := f.store.db.QueryRowContext(ctx, "SELECT deleting_at IS NOT NULL FROM room_groups WHERE id=$1", f.group.ID).Scan(&marked); err != nil || !marked {
			t.Fatalf("notification before mark commit %v %v", marked, err)
		}
		var n int
		if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM rooms WHERE id=$1", room.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		existing = append(existing, n == 1)
		var closed int
		if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM room_events WHERE room_id=$1 AND event_type='room.closed'", room.ID).Scan(&closed); err != nil || closed != 0 {
			t.Fatalf("deletion synthesized close %d %v", closed, err)
		}
	}
	f.store.notify = notify
	key := newUUID(time.Now())
	in := DeleteGroupInput{ConfirmID: f.group.ID}
	if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, in); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, in); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(existing, []bool{true}) {
		t.Fatalf("mark/replay notifications %v", existing)
	}
	if n, err := f.store.PurgeGroups(ctx, time.Now(), notify); err != nil || n != 1 {
		t.Fatalf("purge %d %v", n, err)
	}
	if !slices.Equal(existing, []bool{true, true, false}) {
		t.Fatalf("notification commit order %v", existing)
	}
}
