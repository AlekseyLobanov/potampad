package storage

import (
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"go.uber.org/zap"
)

func TestClassroomOperationMigration(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openFreshRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			now := time.Now().UTC()
			id := newUUID(now)
			roomID := newUUID(now.Add(time.Second))
			if _, err := db.ExecContext(t.Context(), `INSERT INTO operations(id,principal,request_id,request_digest,state,created_at,kind) VALUES($1,'admin::POST:/test',$2,$3,'pending',$4,'group_action')`, id, newUUID(now.Add(2*time.Second)), make([]byte, 32), store.timestamp(now)); err != nil {
				t.Fatalf("async operation schema: %v", err)
			}
			if _, err := db.ExecContext(t.Context(), `INSERT INTO operation_items(operation_id,room_id,status,snapshot_version) VALUES($1,$2,'pending',1)`, id, roomID); err != nil {
				t.Fatalf("historical deleted identity: %v", err)
			}
			if err := MigrateTo(t.Context(), db, driver, 16, false); err == nil {
				t.Fatal("Down silently discarded historical room identity")
			}
			var count int
			if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM operation_items WHERE operation_id=$1", id).Scan(&count); err != nil || count != 1 {
				t.Fatalf("failed Down lost snapshot: %d %v", count, err)
			}
			if _, err := db.ExecContext(t.Context(), "DELETE FROM operations WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
			if err := MigrateTo(t.Context(), db, driver, 16, false); err != nil {
				t.Fatal(err)
			}
			if err := Migrate(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestClassroomOperationsMigrationPreserves16(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkOperationMigrationSeed(t, driver) })
	}
}

func checkOperationMigrationSeed(t *testing.T, driver string) {
	t.Helper()
	f := operationFixtureFromDB(t, driver, openFreshRoomContractDB(t, driver))
	room := f.room(t, nil)
	if err := MigrateTo(t.Context(), f.store.db, driver, 16, false); err != nil {
		t.Fatal(err)
	}
	var receipt, result string
	if err := f.store.db.QueryRowContext(t.Context(), "SELECT id,result FROM operations WHERE room_id=$1", room.ID).Scan(&receipt, &result); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(t.Context(), "INSERT INTO operation_items(operation_id,room_id,status,code,version) VALUES($1,$2,'completed','legacy',7)", receipt, room.ID); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(t.Context(), f.store.db, driver); err != nil {
		t.Fatal(err)
	}
	var after, kind, state string
	if err := f.store.db.QueryRowContext(t.Context(), "SELECT result,kind,state FROM operations WHERE id=$1", receipt).Scan(&after, &kind, &state); err != nil || after != result || kind != "creation" || state != "completed" {
		t.Fatalf("receipt lost: %s %s %s %v", after, kind, state, err)
	}
	var status, code string
	var version int64
	if err := f.store.db.QueryRowContext(t.Context(), "SELECT status,code,version FROM operation_items WHERE operation_id=$1 AND room_id=$2", receipt, room.ID).Scan(&status, &code, &version); err != nil || status != "completed" || code != "legacy" || version != 7 {
		t.Fatalf("legacy item lost %s %s %d %v", status, code, version, err)
	}
	if driver == "sqlite" {
		rows, err := f.store.db.QueryContext(t.Context(), "PRAGMA foreign_key_check")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		if rows.Next() {
			t.Fatal("migration left FK violation")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClassroomOperationsMigrationDelegateOrigins(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkLegacyDelegateOrigins(t, driver) })
	}
}

func checkLegacyDelegateOrigins(t *testing.T, driver string) {
	t.Helper()
	f := operationFixtureFromDB(t, driver, openFreshRoomContractDB(t, driver))
	room := f.room(t, nil)
	expiry := time.Now().Add(time.Hour)
	only, err := f.store.DelegateReview(t.Context(), room.ID, access.Hash("legacy-delegate-only"), expiry)
	if err != nil {
		t.Fatal(err)
	}
	mixed, err := f.store.DelegateReview(t.Context(), room.ID, access.Hash("legacy-mixed-origin"), expiry)
	if err != nil {
		t.Fatal(err)
	}
	digest := access.Hash("legacy-real-session")
	if _, err := f.store.db.ExecContext(t.Context(), `INSERT INTO sessions(id,room_id,participant_id,token_hash,created_at,expires_at,delegated) SELECT $1,room_id,participant_id,$2,created_at,expires_at,FALSE FROM sessions WHERE id=$3`, newUUID(time.Now()), digest[:], mixed.Session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(t.Context(), "UPDATE sessions SET revoked_at=created_at,expires_at=created_at WHERE id=$1", only.Session.ID); err != nil {
		t.Fatal(err)
	}
	if err := MigrateTo(t.Context(), f.store.db, driver, 16, false); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(t.Context(), f.store.db, driver); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{only.Session.ParticipantID: true, mixed.Session.ParticipantID: false} {
		var got bool
		if err := f.store.db.QueryRowContext(t.Context(), "SELECT delegated_only FROM participants WHERE id=$1", id).Scan(&got); err != nil || got != want {
			t.Fatalf("legacy origin %s=%v want%v %v", id, got, want, err)
		}
	}
	if _, err := f.store.db.ExecContext(t.Context(), "DELETE FROM sessions WHERE participant_id=$1", only.Session.ParticipantID); err != nil {
		t.Fatal(err)
	}
	if err := MigrateTo(t.Context(), f.store.db, driver, 16, false); err == nil {
		t.Fatal("downgrade erased cleaned delegation provenance")
	}
	var retained bool
	if err := f.store.db.QueryRowContext(t.Context(), "SELECT delegated_only FROM participants WHERE id=$1", only.Session.ParticipantID).Scan(&retained); err != nil || !retained {
		t.Fatalf("failed Down lost origin %v %v", retained, err)
	}
}
