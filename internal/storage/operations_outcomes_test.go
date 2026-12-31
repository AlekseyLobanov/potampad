package storage

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

type operationFixture struct {
	store  *Rooms
	group  RoomGroup
	actor  Principal
	worker *Operations
}

func newOperationFixture(t *testing.T, driver string) operationFixture {
	t.Helper()
	return operationFixtureFromDB(t, driver, openRoomContractDB(t, driver))
}

func operationFixtureFromDB(t *testing.T, driver string, db *sql.DB) operationFixture {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), db)
	actor := Principal{Kind: PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "Exam"})
	if err != nil {
		t.Fatal(err)
	}
	return operationFixture{store, group, actor, NewOperations(store, func() bool { return true })}
}

func (f operationFixture) room(t *testing.T, limit *int64) ManagedRoom {
	t.Helper()
	room, err := f.store.CreateManagedRoom(t.Context(), f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &f.group.ID, TimeLimitMS: limit, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	return room
}

func (f operationFixture) start(t *testing.T, action GroupAction) Operation {
	t.Helper()
	op, err := f.store.StartGroupAction(t.Context(), f.actor, f.group.ID, newUUID(time.Now()), action)
	if err != nil {
		t.Fatal(err)
	}
	return op
}

func (f operationFixture) drain(t *testing.T, id string) Operation {
	t.Helper()
	for {
		applied, err := f.worker.ApplyNext(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !applied {
			break
		}
	}
	op, err := f.store.ReadOperation(t.Context(), id, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	return op
}

func TestClassroomOperationsOutcomes(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkOperationOutcomes(t, driver) })
	}
}

func checkOperationOutcomes(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	limit := int64(10000)
	delta := int64(1000)
	rooms := map[string]ManagedRoom{}
	for _, name := range []string{"closed", "changed", "deleted", "success", "no-limit"} {
		value := &limit
		if name == "no-limit" {
			value = nil
		}
		rooms[name] = f.room(t, value)
	}
	op := f.start(t, GroupAction{Action: operationExtend, DeltaMS: &delta})
	if _, _, err := f.store.CloseManagedRoom(t.Context(), f.actor, rooms["closed"].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PatchManagedMetadata(t.Context(), f.actor, rooms["changed"].ID, MetadataPatch{ExpectedVersion: 1, Notes: new("changed")}); err != nil {
		t.Fatal(err)
	}
	tx, err := f.store.beginWrite(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := purgeRoom(t.Context(), tx, rooms["deleted"].ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := f.drain(t, op.ID)
	if got.Counters.Total != 5 || got.Counters.Succeeded != 1 || got.Counters.Skipped != 3 || got.Counters.Conflict != 1 {
		t.Fatalf("counters %+v", got)
	}
	expected := map[string]string{rooms["closed"].ID: "closed", rooms["changed"].ID: "version_conflict", rooms["deleted"].ID: "deleted", rooms["success"].ID: "applied", rooms["no-limit"].ID: "no_time_limit"}
	for _, item := range got.Items {
		if item.Code == nil || *item.Code != expected[item.RoomID] {
			t.Fatalf("outcome %+v", item)
		}
	}
}

func TestClassroomOperationsRollback(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkOperationRollback(t, driver) })
	}
}

func checkOperationRollback(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	limit := int64(10000)
	delta := int64(1000)
	room := f.room(t, &limit)
	op := f.start(t, GroupAction{Action: operationExtend, DeltaMS: &delta})
	create, drop := `CREATE TRIGGER reject_operation_outcome BEFORE UPDATE ON operation_items BEGIN SELECT RAISE(ABORT,'synthetic outcome failure'); END`, `DROP TRIGGER reject_operation_outcome`
	if driver == "postgres" {
		if _, err := f.store.db.ExecContext(t.Context(), `CREATE FUNCTION reject_operation_outcome() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic outcome failure'; END $$`); err != nil {
			t.Fatal(err)
		}
		create = `CREATE TRIGGER reject_operation_outcome BEFORE UPDATE ON operation_items FOR EACH ROW EXECUTE FUNCTION reject_operation_outcome()`
		drop = `DROP TRIGGER reject_operation_outcome ON operation_items`
	}
	if _, err := f.store.db.ExecContext(t.Context(), create); err != nil {
		t.Fatal(err)
	}
	if applied, err := f.worker.ApplyNext(t.Context(), op.ID); err == nil || applied {
		t.Fatalf("failure not surfaced: %v %v", applied, err)
	}
	var value int64
	if err := f.store.db.QueryRowContext(t.Context(), "SELECT time_limit_ms FROM room_extensions WHERE room_id=$1", room.ID).Scan(&value); err != nil || value != limit {
		t.Fatalf("rolled back mutation: %d %v", value, err)
	}
	if _, err := f.store.db.ExecContext(t.Context(), drop); err != nil {
		t.Fatal(err)
	}
	got := f.drain(t, op.ID)
	if got.Counters.Succeeded != 1 {
		t.Fatalf("recovery %+v", got)
	}
	if err := f.store.db.QueryRowContext(t.Context(), "SELECT time_limit_ms FROM room_extensions WHERE room_id=$1", room.ID).Scan(&value); err != nil || value != limit+delta {
		t.Fatalf("exactly once: %d %v", value, err)
	}
}

func TestClassroomOperationsRetention(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkOperationRetention(t, driver) })
	}
}

func checkOperationRetention(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	limit := int64(10000)
	f.room(t, &limit)
	pending := f.start(t, GroupAction{Action: "close"})
	if _, err := f.store.PruneTerminalOperations(t.Context(), time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ReadOperation(t.Context(), pending.ID, 50, ""); err != nil {
		t.Fatalf("unfinished expired: %v", err)
	}
	got := f.drain(t, pending.ID)
	if got.FinishedAt == nil {
		t.Fatal("no finish timestamp")
	}
	if _, err := f.store.PruneTerminalOperations(t.Context(), got.FinishedAt.Add(24*time.Hour-time.Microsecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ReadOperation(t.Context(), pending.ID, 50, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PruneTerminalOperations(t.Context(), got.FinishedAt.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ReadOperation(t.Context(), pending.ID, 50, ""); !errors.Is(err, ErrOperationNotFound) {
		t.Fatalf("terminal retention: %v", err)
	}
}

func TestClassroomOperationsWindow(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkOperationWindow(t, driver) })
	}
}

func checkOperationWindow(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	now := time.Now().UTC().Truncate(time.Microsecond)
	begin := now.Add(-time.Hour)
	end := now.Add(time.Hour)
	limit := int64(2 * time.Hour / time.Millisecond)
	delta := int64(1000)
	room, err := f.store.CreateManagedRoom(t.Context(), f.actor, newUUID(now), ManagedRoomInput{GroupID: &f.group.ID, BeginAt: &begin, EndAt: &end, TimeLimitMS: &limit, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(t.Context(), "UPDATE rooms SET interview_started_at=$2 WHERE id=$1", room.ID, f.store.timestamp(now)); err != nil {
		t.Fatal(err)
	}
	got := f.drain(t, f.start(t, GroupAction{Action: operationExtend, DeltaMS: &delta}).ID)
	if got.Items[0].Code == nil || *got.Items[0].Code != "capped_by_window" {
		t.Fatalf("cap %+v", got)
	}
	moved := begin.Add(time.Minute)
	newEnd := end.Add(time.Minute)
	got = f.drain(t, f.start(t, GroupAction{Action: "window", BeginAt: OptionalTime{Set: true, Value: &moved}, EndAt: OptionalTime{Set: true, Value: &newEnd}}).ID)
	if got.Counters.Succeeded != 1 {
		t.Fatalf("begin %+v", got)
	}
	got = f.drain(t, f.start(t, GroupAction{Action: "window", BeginAt: OptionalTime{Set: true, Value: &begin}, EndAt: OptionalTime{Set: true, Value: &newEnd}}).ID)
	if got.Counters.Succeeded != 1 {
		t.Fatalf("window %+v", got)
	}
	delta = maxTimeLimitMS
	got = f.drain(t, f.start(t, GroupAction{Action: operationExtend, DeltaMS: &delta}).ID)
	if got.Counters.Conflict != 1 || got.Items[0].Code == nil || *got.Items[0].Code != "invalid_time" {
		t.Fatalf("overflow %+v", got)
	}
}

func TestClassroomOperationsGroupExpiry(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			f := newOperationFixture(t, driver)
			f.room(t, nil)
			op := f.start(t, GroupAction{Action: "close"})
			now := time.Now().UTC()
			if _, err := f.store.db.ExecContext(t.Context(), "UPDATE room_groups SET expires_at=$2 WHERE id=$1", f.group.ID, f.store.timestamp(now)); err != nil {
				t.Fatal(err)
			}
			got := f.drain(t, op.ID)
			if got.State != "failed" || got.Counters.Stopped != 1 || got.Items[0].Code == nil || *got.Items[0].Code != "group_unavailable" {
				t.Fatalf("expired group %+v", got)
			}
		})
	}
}

func TestClassroomOperationsConcurrent(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkOperationConcurrent(t, driver) })
	}
}

func checkOperationConcurrent(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	limit := int64(10000)
	delta := int64(1000)
	room := f.room(t, &limit)
	op := f.start(t, GroupAction{Action: operationExtend, DeltaMS: &delta})
	done := make(chan error, 2)
	for range 2 {
		go func() { _, err := f.worker.ApplyNext(t.Context(), op.ID); done <- err }()
	}
	for range 2 {
		err := <-done
		if err != nil && !strings.Contains(err.Error(), "SQLITE_BUSY") {
			t.Fatal(err)
		}
	}
	got := f.drain(t, op.ID)
	if got.Counters.Succeeded != 1 {
		t.Fatalf("concurrent outcomes %+v", got)
	}
	var value int64
	if err := f.store.db.QueryRowContext(t.Context(), "SELECT time_limit_ms FROM room_extensions WHERE room_id=$1", room.ID).Scan(&value); err != nil || value != limit+delta {
		t.Fatalf("concurrent extension %d %v", value, err)
	}
}

func TestClassroomOperationsEmptyWindowNotCapped(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			f := newOperationFixture(t, driver)
			begin := time.Now().UTC().Add(time.Hour)
			end := begin.Add(time.Hour)
			limit := int64(10000)
			delta := int64(1000)
			if _, err := f.store.CreateManagedRoom(t.Context(), f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &f.group.ID, BeginAt: &begin, EndAt: &end, TimeLimitMS: &limit, Policy: settings.DefaultPolicy()}); err != nil {
				t.Fatal(err)
			}
			got := f.drain(t, f.start(t, GroupAction{Action: operationExtend, DeltaMS: &delta}).ID)
			if got.Items[0].Code == nil || *got.Items[0].Code != "applied" {
				t.Fatalf("unstarted cap inferred: %+v", got)
			}
		})
	}
}

func TestClassroomOperationsCollapsedWindow(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			f := newOperationFixture(t, driver)
			begin := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
			end := begin.Add(time.Nanosecond)
			_, err := f.store.StartGroupAction(t.Context(), f.actor, f.group.ID, newUUID(time.Now()), GroupAction{Action: "window", BeginAt: OptionalTime{Set: true, Value: &begin}, EndAt: OptionalTime{Set: true, Value: &end}})
			if !errors.Is(err, collaboration.ErrInvalidRequest) {
				t.Fatalf("collapsed window accepted: %v", err)
			}
			var count int
			if err := f.store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM operations WHERE kind='group_action'").Scan(&count); err != nil || count != 0 {
				t.Fatalf("invalid operation persisted: %d %v", count, err)
			}
		})
	}
}
