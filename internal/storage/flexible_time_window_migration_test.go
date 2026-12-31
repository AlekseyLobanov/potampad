package storage

import (
	"reflect"
	"testing"
	"time"
)

func TestFlexibleTimeWindowMigration(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkFlexibleTimeWindowMigration(t, driver) })
	}
}

func checkFlexibleTimeWindowMigration(t *testing.T, driver string) {
	t.Helper()
	f := operationFixtureFromDB(t, driver, openFreshRoomContractDB(t, driver))
	room := f.room(t, nil)
	ctx := t.Context()
	db := f.store.db
	if err := MigrateTo(ctx, db, driver, 19, false); err != nil {
		t.Fatal(err)
	}
	begin := time.Now().UTC().Truncate(time.Microsecond)
	end := begin.Add(time.Hour)
	if _, err := db.ExecContext(ctx, `UPDATE room_extensions SET title='migration title',notes='migration notes',begin_at=$2,end_at=$3,time_limit_ms=10000,deadline_at=$3,max_users=2,profile_manifest=$4,prelude='prelude',postlude='postlude',close_reason='admin_closed',version=7 WHERE room_id=$1`, room.ID, f.store.timestamp(begin), f.store.timestamp(end), `{"migration":"fixture"}`); err != nil {
		t.Fatal(err)
	}
	legacy, err := f.store.Create(ctx, roomInput("legacy-window-"+newUUID(time.Now())))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO room_extensions(room_id,close_reason,version) VALUES($1,'admin_closed',0)`, legacy.ID); err != nil {
		t.Fatal(err)
	}
	before, legacyBefore := extensionSnapshot(t, f.store, room.ID), extensionSnapshot(t, f.store, legacy.ID)
	if err := Migrate(ctx, db, driver); err != nil {
		t.Fatal(err)
	}
	if got := extensionSnapshot(t, f.store, room.ID); !reflect.DeepEqual(got, before) {
		t.Fatalf("extension data changed: before=%v after=%v", before, got)
	}
	if got := extensionSnapshot(t, f.store, legacy.ID); !reflect.DeepEqual(got, legacyBefore) {
		t.Fatalf("legacy reason-only extension changed: before=%v after=%v", legacyBefore, got)
	}
	checkFlexibleWindowMigrationIndexes(t, f.store)
	if _, err := db.ExecContext(ctx, `UPDATE room_extensions SET begin_at=NULL WHERE room_id=$1`, room.ID); err != nil {
		t.Fatal(err)
	}
	partial := extensionSnapshot(t, f.store, room.ID)
	if err := MigrateTo(ctx, db, driver, 19, false); err == nil {
		t.Fatal("rollback silently discarded independently set window edge")
	}
	if got := extensionSnapshot(t, f.store, room.ID); !reflect.DeepEqual(got, partial) {
		t.Fatalf("failed rollback changed room: before=%v after=%v", partial, got)
	}
	if _, err := db.ExecContext(ctx, `UPDATE room_extensions SET begin_at=$2 WHERE room_id=$1`, room.ID, f.store.timestamp(begin)); err != nil {
		t.Fatal(err)
	}
	if err := MigrateTo(ctx, db, driver, 19, false); err != nil {
		t.Fatal(err)
	}
	if got := extensionSnapshot(t, f.store, room.ID); !reflect.DeepEqual(got, before) {
		t.Fatalf("rollback changed room: before=%v after=%v", before, got)
	}
}

func extensionSnapshot(t *testing.T, store *Rooms, id string) []any {
	t.Helper()
	values := make([]any, 14)
	pointers := make([]any, len(values))
	for i := range values {
		pointers[i] = &values[i]
	}
	if err := store.db.QueryRowContext(t.Context(), `SELECT room_id,group_id,title,notes,begin_at,end_at,time_limit_ms,deadline_at,max_users,profile_manifest,prelude,postlude,close_reason,version FROM room_extensions WHERE room_id=$1`, id).Scan(pointers...); err != nil {
		t.Fatal(err)
	}
	return values
}

func checkFlexibleWindowMigrationIndexes(t *testing.T, store *Rooms) {
	t.Helper()
	query := `SELECT COUNT(*) FROM pg_indexes WHERE schemaname=current_schema() AND tablename='room_extensions' AND indexname IN ('room_extensions_group_idx','room_extensions_deadline_idx')`
	if store.driver == sqliteDriver {
		query = `SELECT COUNT(*) FROM pragma_index_list('room_extensions') WHERE name IN ('room_extensions_group_idx','room_extensions_deadline_idx')`
	}
	var count int
	if err := store.db.QueryRowContext(t.Context(), query).Scan(&count); err != nil || count != 2 {
		t.Fatalf("room extension indexes: %d %v", count, err)
	}
}
