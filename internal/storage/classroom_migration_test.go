package storage

import (
	"database/sql"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestClassroomUpgrade(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openCanonicalMigrationDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			actors := [2]collaboration.Actor{classroomLegacyRoom(t, store), classroomLegacyRoom(t, store)}
			classroomEditBeforeClose(t, store, actors[1])
			before, _, err := store.CloseRoom(t.Context(), actors[1])
			if err != nil {
				t.Fatal(err)
			}
			fixture := classroomDowngradeFixture(t, store)
			if err := Migrate(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
			assertClassroomFixture(t, store, fixture)
			checkClassroomLegacyPolicies(t, store, actors)
			after, _, err := store.CloseRoom(t.Context(), actors[1])
			if err != nil || before != after {
				t.Fatalf("final boundary changed: %+v %+v %v", before, after, err)
			}
			t.Run("classroom schema", func(t *testing.T) { checkClassroomTables(t, db) })
			t.Run("nullable final boundary", func(t *testing.T) { checkClassroomFinal(t, store, before) })
			t.Run("foreign keys", func(t *testing.T) { checkClassroomForeignKeys(t, store, before.RoomID) })
		})
		t.Run(driver+" empty rollback", func(t *testing.T) {
			db := openCanonicalMigrationDB(t, driver)
			if err := MigrateTo(t.Context(), db, driver, 0, false); err != nil {
				t.Fatal(err)
			}
			if err := Migrate(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func classroomEditBeforeClose(t *testing.T, store *Rooms, actor collaboration.Actor) {
	t.Helper()
	_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collaboration.NewService(store).PushBatch(t.Context(), actor, editRequest(client, `[[0,"Keep this solution"]]`)); err != nil {
		t.Fatal(err)
	}
}

func checkClassroomLegacyPolicies(t *testing.T, store *Rooms, actors [2]collaboration.Actor) {
	t.Helper()
	for _, actor := range actors {
		state, err := store.Account(t.Context(), actor.Alias, actor.Token)
		if err != nil {
			t.Fatal(err)
		}
		projected, err := json.Marshal(settings.ProjectPolicy(state.Policy, true))
		if err != nil || !strings.Contains(string(projected), `"preload_mode":"lazy"`) {
			t.Fatalf("legacy room lost lazy mode: %s %v", projected, err)
		}
	}
}

func classroomLegacyRoom(t *testing.T, store *Rooms) collaboration.Actor {
	t.Helper()
	in := roomInput("classroom-" + newUUID(time.Now()))
	execution := settings.DefaultExecutionPolicy()
	in.Policy.CodeExecution = &execution
	room, err := store.Create(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	// Persist an actual pre-00014 execution snapshot, with no preparation keys.
	legacy, err := json.Marshal(in.Policy)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot map[string]any
	if err := json.Unmarshal(legacy, &snapshot); err != nil {
		t.Fatal(err)
	}
	executionJSON := snapshot["code_execution"].(map[string]any)
	for _, key := range []string{"preload_mode", "preload_timeout", "preload_retries"} {
		delete(executionJSON, key)
	}
	legacy, err = json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_settings SET policy_json=$1 WHERE room_id=$2", string(legacy), room.ID); err != nil {
		t.Fatal(err)
	}
	return collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
}

func checkClassroomTables(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, query := range []string{
		"SELECT * FROM api_tokens WHERE 1=0", "SELECT * FROM room_groups WHERE 1=0",
		"SELECT * FROM room_extensions WHERE 1=0", "SELECT * FROM room_admissions WHERE 1=0",
		"SELECT * FROM file_blobs WHERE 1=0", "SELECT * FROM group_files WHERE 1=0",
		"SELECT * FROM room_files WHERE 1=0", "SELECT * FROM management_audit WHERE 1=0",
		"SELECT * FROM operations WHERE 1=0", "SELECT * FROM operation_items WHERE 1=0",
	} {
		rows, err := db.QueryContext(t.Context(), query)
		if err != nil {
			t.Fatalf("missing classroom table: %s: %v", query, err)
		}
		_ = rows.Close()
	}
}

func checkClassroomFinal(t *testing.T, store *Rooms, before CloseResult) {
	t.Helper()
	if _, err := store.db.ExecContext(t.Context(), "UPDATE rooms SET closed_by=NULL WHERE id=$1", before.RoomID); err != nil {
		t.Fatal(err)
	}
	tx, err := store.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	final, err := readFinalRoom(t.Context(), tx, before.RoomID)
	_ = tx.Rollback()
	if err != nil || final.ClosedBy != "" || final.FinalRevision != before.FinalRevision || final.FinalEventSeq != before.FinalEventSeq {
		t.Fatalf("nullable final boundary: %+v %v", final, err)
	}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE rooms SET final_revision=NULL WHERE id=$1", before.RoomID); err == nil {
		t.Fatal("closed room final boundary optional")
	}
}

func checkClassroomForeignKeys(t *testing.T, store *Rooms, roomID string) {
	t.Helper()
	invalid := newUUID(time.Now())
	if _, err := store.db.ExecContext(t.Context(), "UPDATE rooms SET closed_by=$1 WHERE id=$2", invalid, roomID); err == nil {
		t.Fatal("reviewer foreign key disabled")
	}
	if _, err := store.db.ExecContext(t.Context(), "INSERT INTO room_extensions(room_id,title,notes,version) VALUES($1,'','',1)", invalid); err == nil {
		t.Fatal("extension room foreign key disabled")
	}
	if store.driver != "sqlite" {
		return
	}
	var fk int
	if err := store.db.QueryRowContext(t.Context(), "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign key enforcement lost: %d %v", fk, err)
	}
	rows, err := store.db.QueryContext(t.Context(), "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Error("upgrade left invalid foreign keys")
	}
	_ = rows.Close()
}

func TestClassroomUpgradeArchiveAndReview(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openCanonicalMigrationDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			actor, id, client := archiveFixture(t, store, false)
			note, err := store.CreateReviewNote(t.Context(), actor, history.NoteCreate{Text: "Keep this review"})
			if err != nil {
				t.Fatal(err)
			}
			// An open interval is another cascading child of rooms.
			if _, err := db.ExecContext(t.Context(), `INSERT INTO review_intervals(room_id,id,client_id,participant_id,display_name,kind,source,observed_at) VALUES($1,$2,$3,$4,'Reviewer','focus','browser',$5)`, id, newUUID(time.Now()), client, note.Author, store.timestamp(time.Now())); err != nil {
				t.Fatal(err)
			}
			if _, _, err := store.CloseRoom(t.Context(), actor); err != nil {
				t.Fatal(err)
			}
			drainArchive(t, store, config.Archive{Events: true, Snapshots: true, StepsPerSweep: 1, BlockBytes: 2048, BlockEvents: 4, SnapshotMinBytes: 64, MinSavingsPercent: 15})
			before, beforeCut := archiveViews(t, store, actor, client)
			fixture := classroomDowngradeFixture(t, store)
			if err := Migrate(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
			assertClassroomFixture(t, store, fixture)
			after, afterCut := archiveViews(t, store, actor, client)
			assertArchiveViews(t, before, after)
			assertArchiveCut(t, beforeCut, afterCut)
			for _, query := range []string{"SELECT COUNT(*) FROM review_note_versions WHERE room_id=$1", "SELECT COUNT(*) FROM review_intervals WHERE room_id=$1", "SELECT COUNT(*) FROM room_archive_progress WHERE room_id=$1"} {
				var count int
				if err := db.QueryRowContext(t.Context(), query, id).Scan(&count); err != nil || count != 1 {
					t.Fatalf("upgrade lost cascading child: %s = %d, %v", query, count, err)
				}
			}
		})
	}
}

func TestClassroomUpgradeContractIsolation(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			first := NewRooms(driver, zap.NewNop(), openFreshRoomContractDB(t, driver))
			in := roomInput("isolated-" + newUUID(time.Now()))
			if _, err := first.Create(t.Context(), in); err != nil {
				t.Fatal(err)
			}
			second := NewRooms(driver, zap.NewNop(), openFreshRoomContractDB(t, driver))
			reserved, err := second.AliasReserved(t.Context(), in.Alias)
			if err != nil || reserved {
				t.Fatalf("fresh contract database sees another fixture: reserved=%v err=%v", reserved, err)
			}
			if _, err := second.Create(t.Context(), in); err != nil {
				t.Fatalf("fixtures cannot reuse an alias independently: %v", err)
			}
		})
	}
}

// Build genuine old-schema fixtures by downgrading only ordinary version1/2 data.
// Compare raw persisted rows independently of current repository access methods.
func classroomDowngradeFixture(t *testing.T, store *Rooms) map[string][]string {
	t.Helper()
	for _, table := range []string{"room_extensions", "room_admissions"} {
		var count int
		if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("nonlegacy fixture %s count%d %v", table, count, err)
		}
	}
	before := classroomFixtureRows(t, store)
	if err := MigrateTo(t.Context(), store.db, store.driver, 13, false); err != nil {
		t.Fatal(err)
	}
	var version int64
	if err := store.db.QueryRowContext(t.Context(), "SELECT MAX(version_id) FROM goose_db_version WHERE is_applied=true").Scan(&version); err != nil || version != 13 {
		t.Fatalf("fixture schema%d %v", version, err)
	}
	assertClassroomFixture(t, store, before)
	return before
}

func assertClassroomFixture(t *testing.T, store *Rooms, want map[string][]string) {
	t.Helper()
	if got := classroomFixtureRows(t, store); !reflect.DeepEqual(got, want) {
		t.Fatalf("migration changed persisted legacy fixture\ngot%v\nwant%v", got, want)
	}
	assertMigratedLegacyParticipantOrigins(t, store)
}

func classroomFixtureRows(t *testing.T, store *Rooms) map[string][]string {
	t.Helper()
	result := make(map[string][]string)
	for _, query := range []string{"SELECT * FROM rooms", "SELECT id,room_id,role,initial_display_name,display_name,joined_at FROM participants", "SELECT * FROM sessions", "SELECT * FROM clients", "SELECT * FROM document_heads", "SELECT * FROM room_events", "SELECT * FROM edit_batches", "SELECT * FROM snapshots", "SELECT * FROM review_note_versions", "SELECT * FROM review_intervals", "SELECT * FROM room_archive_blocks", "SELECT * FROM room_archive_progress"} {
		rows, err := store.db.QueryContext(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]any, len(columns))
			refs := make([]any, len(columns))
			for i := range values {
				refs[i] = &values[i]
			}
			if err := rows.Scan(refs...); err != nil {
				t.Fatal(err)
			}
			record := make(map[string]any, len(columns))
			for i, col := range columns {
				record[col] = values[i]
			}
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			result[query] = append(result[query], string(raw))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		sort.Strings(result[query])
	}
	return result
}

// Compare legacy fields across schemas, then separately validate the additive017
// origin against the fixture's preserved session provenance.
func assertMigratedLegacyParticipantOrigins(t *testing.T, store *Rooms) {
	t.Helper()
	var version int64
	if err := store.db.QueryRowContext(t.Context(), "SELECT MAX(version_id) FROM goose_db_version WHERE is_applied=TRUE").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 17 {
		return
	} // The old schema has no delegated_only column.
	type origin struct{ student, delegated bool }
	history := make(map[string]origin)
	sessions, err := store.db.QueryContext(t.Context(), "SELECT participant_id,delegated FROM sessions")
	if err != nil {
		t.Fatal(err)
	}
	for sessions.Next() {
		var id string
		var delegated bool
		if err := sessions.Scan(&id, &delegated); err != nil {
			_ = sessions.Close()
			t.Fatal(err)
		}
		value := history[id]
		if delegated {
			value.delegated = true
		} else {
			value.student = true
		}
		history[id] = value
	}
	if err := sessions.Err(); err != nil {
		_ = sessions.Close()
		t.Fatal(err)
	}
	if err := sessions.Close(); err != nil {
		t.Fatal(err)
	}
	participants, err := store.db.QueryContext(t.Context(), "SELECT id,delegated_only FROM participants")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = participants.Close() }()
	for participants.Next() {
		var id string
		var got bool
		if err := participants.Scan(&id, &got); err != nil {
			t.Fatal(err)
		}
		value := history[id]
		want := value.delegated && !value.student
		if got != want {
			t.Fatalf("upgraded legacy participant%s delegated_only=%v want%v (history%+v)", id, got, want, value)
		}
	}
	if err := participants.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestClassroomAliasUpgrade(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openFreshRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			actor := Principal{Kind: PrincipalAdmin}
			group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "Legacy"})
			if err != nil {
				t.Fatal(err)
			}
			in := ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()}
			old, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), in)
			if err != nil {
				t.Fatal(err)
			}
			oldAlias := "class-" + old.ID
			if _, err := db.ExecContext(t.Context(), "UPDATE rooms SET alias=$2 WHERE id=$1", old.ID, oldAlias); err != nil {
				t.Fatal(err)
			}
			if err := MigrateTo(t.Context(), db, driver, 17, false); err != nil {
				t.Fatal(err)
			}
			if err := Migrate(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
			existing, err := store.GetManagedRoom(t.Context(), old.ID)
			if err != nil || existing.Alias != oldAlias {
				t.Fatalf("legacy alias %q %v", existing.Alias, err)
			}
			if _, err := store.Availability(t.Context(), oldAlias); err != nil {
				t.Fatal(err)
			}
			newRoom, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), in)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Availability(t.Context(), newRoom.Alias); err != nil {
				t.Fatal(err)
			}
		})
	}
}
