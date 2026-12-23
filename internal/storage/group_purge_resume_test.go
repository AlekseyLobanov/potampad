package storage

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestGroupPurgePartialFailureRestart(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) { checkPurgeRestart(t, driver) })
	}
}

func checkPurgeRestart(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	ctx := t.Context()
	ids := make([]string, 0, 2)
	for range 2 {
		r, err := f.store.CreateManagedRoom(ctx, f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &f.group.ID, Content: "preserve", Policy: settings.DefaultPolicy()})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	slices.Sort(ids)
	target := ids[1]
	restore := installPurgeFault(t, f.store, target)
	if _, err := f.store.PutFile(ctx, FileOwner{Scope: "room", ID: target, Principal: f.actor}, "private.csv", strings.NewReader("retain after failed purge"), ""); err != nil {
		t.Fatal(err)
	}
	key := newUUID(time.Now())
	if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, DeleteGroupInput{ConfirmID: f.group.ID}); err != nil {
		t.Fatal(err)
	}
	if n, err := f.store.PurgeGroups(ctx, time.Now(), nil); err == nil || n != 0 {
		t.Fatalf("fault ignored %d %v", n, err)
	}
	assertFailedPurgePreserved(t, f.store, target)
	var count int
	if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM rooms WHERE id=$1", ids[0]).Scan(&count); err != nil || count != 0 {
		t.Fatalf("previous committed member restored %d %v", count, err)
	}
	var finished any
	if err := f.store.db.QueryRowContext(ctx, "SELECT finished_at FROM operations WHERE request_id=$1", key).Scan(&finished); err != nil || finished != nil {
		t.Fatalf("unfinished delete receipt %v %v", finished, err)
	}
	restore()
	restarted := NewRooms(driver, zap.NewNop(), f.store.db)
	if n, err := restarted.PurgeGroups(ctx, time.Now(), nil); err != nil || n != 1 {
		t.Fatalf("restart %d %v", n, err)
	}
	if err := restarted.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, DeleteGroupInput{ConfirmID: f.group.ID}); err != nil {
		t.Fatalf("durable receipt lost %v", err)
	}
}

func assertFailedPurgePreserved(t *testing.T, s *Rooms, id string) {
	t.Helper()
	ctx := t.Context()
	for _, table := range []string{"rooms", "document_heads", "room_settings", "snapshots", "room_events", "room_files", "management_audit"} {
		column := "room_id"
		if table == "rooms" {
			column = "id"
		}
		var n int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE "+column+"=$1", id).Scan(&n); err != nil || n == 0 {
			t.Fatalf("partial purge lost %s n%d %v", table, n, err)
		}
	}
	var gone int
	var result any
	if err := s.db.QueryRowContext(ctx, "SELECT gone,result FROM operations WHERE room_id=$1 AND kind='creation'", id).Scan(&gone, &result); err != nil || gone != 0 || result == nil {
		t.Fatalf("failed purge redacted receipt %d %v %v", gone, result, err)
	}
}

func installPurgeFault(t *testing.T, s *Rooms, id string) func() {
	t.Helper()
	return installDeleteFault(t, s, "rooms", id)
}

func installDeleteFault(t *testing.T, s *Rooms, table, id string) func() {
	t.Helper()
	ctx := t.Context()
	if s.driver == sqliteDriver {
		if _, err := s.db.ExecContext(ctx, fmt.Sprintf("CREATE TRIGGER purge_fault BEFORE DELETE ON %s WHEN OLD.id='%s' BEGIN SELECT RAISE(ABORT,'synthetic purge failure'); END", table, id)); err != nil {
			t.Fatal(err)
		}
	} else {
		if _, err := s.db.ExecContext(ctx, fmt.Sprintf("CREATE FUNCTION purge_fault() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF OLD.id::text='%s' THEN RAISE EXCEPTION 'synthetic purge failure'; END IF; RETURN OLD; END $$", id)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, fmt.Sprintf("CREATE TRIGGER purge_fault BEFORE DELETE ON %s FOR EACH ROW EXECUTE FUNCTION purge_fault()", table)); err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		t.Helper()
		query := "DROP TRIGGER purge_fault"
		if s.driver != sqliteDriver {
			query += " ON " + table
		}
		if _, err := s.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGroupPurgeFinalizationRollback(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) {
			checkFinalizationRollback(t, driver)
		})
	}
}

func checkFinalizationRollback(t *testing.T, driver string) {
	t.Helper()

	f := newOperationFixture(t, driver)
	_ = f.room(t, nil)
	ctx := t.Context()
	owner := FileOwner{Scope: "group", ID: f.group.ID, Principal: f.actor}
	if _, err := f.store.PutFile(ctx, owner, "shared.dat", strings.NewReader("private shared"), ""); err != nil {
		t.Fatal(err)
	}
	key := newUUID(time.Now())
	in := DeleteGroupInput{ConfirmID: f.group.ID}
	if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, in); err != nil {
		t.Fatal(err)
	}
	restore := installDeleteFault(t, f.store, "room_groups", f.group.ID)
	if n, err := f.store.PurgeGroups(ctx, time.Now(), nil); err == nil || n != 0 {
		t.Fatalf("finalization fault %d %v", n, err)
	}
	var n int
	if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM rooms").Scan(&n); err != nil || n != 0 {
		t.Fatalf("committed room progress lost %d %v", n, err)
	}
	if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM group_files WHERE group_id=$1", f.group.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("binding lost before failed finalization %d %v", n, err)
	}
	var finished any
	if err := f.store.db.QueryRowContext(ctx, "SELECT finished_at FROM operations WHERE request_id=$1", key).Scan(&finished); err != nil || finished != nil {
		t.Fatalf("receipt finished before physical cleanup %v %v", finished, err)
	}
	restore()
	restarted := NewRooms(driver, zap.NewNop(), f.store.db)
	if n, err := restarted.PurgeGroups(ctx, time.Now(), nil); err != nil || n != 1 {
		t.Fatalf("finalization restart %d %v", n, err)
	}
	if err := restarted.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, in); err != nil {
		t.Fatal(err)
	}
}
