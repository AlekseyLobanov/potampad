package storage

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func TestActiveSnapshotCompression(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openFreshRoomContractDB(t, driver)
			compression := SnapshotCompression{MinBytes: 4096, MinSavingsPercent: 15}
			store := NewRoomsWithSnapshotCompression(driver, zap.NewNop(), db, compression)
			room, owner, guest, ownerClient, guestClient := activeSnapshotRoom(t, store)
			prefix := strings.Repeat("x", 4096)
			first := editRequest(ownerClient, fmt.Sprintf(`[[0,%q]]`, prefix))
			first.Updates = append(first.Updates,
				collaboration.Edit{Changes: json.RawMessage(`[4096,[0,"a"]]`), InputKind: "typing"},
				collaboration.Edit{Changes: json.RawMessage(`[4097,[0,"b"]]`), InputKind: "typing"},
			)
			pushSnapshotBatch(t, store, owner, first, 3)
			assertStoredSnapshot(t, db, room.ID, 2, "", len(prefix)+1)
			assertActiveSnapshotRevision(t, store, owner, 2, prefix+"a")

			stale := editRequest(guestClient, `[[0,"g"],4097]`)
			stale.BaseRevision = 2
			pushSnapshotBatch(t, store, guest, stale, 4)
			assertStoredSnapshot(t, db, room.ID, 4, "", len(prefix)+3)
			assertActiveSnapshotRevision(t, store, owner, 3, prefix+"ab")
			assertActiveSnapshotRevision(t, store, owner, 4, "g"+prefix+"ab")

			restarted := NewRooms(driver, zap.NewNop(), db)
			closedID := createEventOnlyArchive(t, db, restarted)

			// A refused downgrade may already have rolled back migration 00009.
			if err := MigrateTo(t.Context(), db, driver, 7, false); err == nil {
				t.Fatal("downgrade accepted compressed snapshots in an open room")
			}
			if err := CheckArchiveRestoreReady(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
			// A refused downgrade can roll back all later migrations. Bring the
			// schema back to the running binary before using the room API.
			if err := Migrate(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
			assertActiveSnapshotRevision(t, restarted, owner, 2, prefix+"a")
			if err := restarted.RestoreArchive(t.Context()); err != nil {
				t.Fatal(err)
			}
			if countArchive(t, db, countBlocks, closedID) != 0 {
				t.Fatal("restore left event archive blocks in the closed room")
			}
			assertStoredSnapshot(t, db, room.ID, 2, prefix+"a", 0)
			assertStoredSnapshot(t, db, room.ID, 4, "g"+prefix+"ab", 0)
			assertActiveSnapshotRevision(t, restarted, owner, 3, prefix+"ab")
			if err := MigrateTo(t.Context(), db, driver, 7, false); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func createEventOnlyArchive(t *testing.T, db *sql.DB, store *Rooms) string {
	t.Helper()
	_, room, _ := archiveFixture(t, store, true)
	drainArchive(t, store, config.Archive{
		Events: true, StepsPerSweep: 1, BlockBytes: 2048, BlockEvents: 4, MinSavingsPercent: 15,
	})
	if countArchive(t, db, countBlocks, room) == 0 || countArchive(t, db, countCompressedSnapshots, room) != 0 {
		t.Fatal("closed fixture must contain only event archive blocks")
	}
	return room
}

func activeSnapshotRoom(t *testing.T, store *Rooms) (Room, collaboration.Actor, collaboration.Actor, string, string) {
	t.Helper()
	ctx := t.Context()
	in := roomInput("active-snapshot-" + newUUID(time.Now()))
	in.Policy.History.SnapshotEveryRevisions = 2
	room, err := store.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	owner := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
	guest := collaboration.Actor{Alias: in.Alias, Token: access.Hash("snapshot-guest-" + in.Alias)}
	if _, err := store.Join(ctx, JoinInput{Alias: in.Alias, DisplayName: "Guest", Token: guest.Token}); err != nil {
		t.Fatal(err)
	}
	_, ownerClient, err := store.Bootstrap(ctx, owner.Alias, owner.Token)
	if err != nil {
		t.Fatal(err)
	}
	_, guestClient, err := store.Bootstrap(ctx, guest.Alias, guest.Token)
	if err != nil {
		t.Fatal(err)
	}
	return room, owner, guest, ownerClient, guestClient
}

func pushSnapshotBatch(t *testing.T, store *Rooms, actor collaboration.Actor, batch collaboration.BatchRequest, want int64) {
	t.Helper()
	receipt, err := collaboration.NewService(store).PushBatch(t.Context(), actor, batch)
	if err != nil || receipt.LastRevision != want {
		t.Fatalf("snapshot receipt %+v: %v", receipt, err)
	}
}

func assertStoredSnapshot(t *testing.T, db *sql.DB, room string, revision int64, want string, compressedSize int) {
	t.Helper()
	var text string
	var size sql.NullInt64
	var blob []byte
	err := db.QueryRowContext(t.Context(), "SELECT content,archived_size,archived_content FROM snapshots WHERE room_id=$1 AND revision=$2",
		room, revision).Scan(&text, &size, &blob)
	if err != nil || text != want || size.Valid != (compressedSize > 0) || size.Int64 != int64(compressedSize) || (len(blob) > 0) != size.Valid {
		t.Fatalf("snapshot revision %d: stored text length %d, size %v, blob length %d, error %v", revision, len(text), size, len(blob), err)
	}
}

func assertActiveSnapshotRevision(t *testing.T, store *Rooms, actor collaboration.Actor, revision int64, want string) {
	t.Helper()
	view, err := store.ReviewHistory(t.Context(), actor, history.Query{View: history.RevisionView, Revision: revision})
	if err != nil {
		t.Fatal(err)
	}
	if doc := view.(collaboration.Document); doc.Text != want || doc.Revision != revision {
		t.Fatalf("incorrect replay at revision %d", revision)
	}
}

func TestRecordedTimeIndexMigration(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openFreshRoomContractDB(t, driver)
			assertIndex := func(want bool) {
				t.Helper()
				query := "SELECT to_regclass('room_events_time_idx') IS NOT NULL"
				if driver == "sqlite" {
					query = "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='room_events_time_idx' AND type='index')"
				}
				var present bool
				if err := db.QueryRowContext(t.Context(), query).Scan(&present); err != nil || present != want {
					t.Fatalf("recorded-time index present=%v want=%v: %v", present, want, err)
				}
			}
			assertIndex(false)
			if err := MigrateTo(t.Context(), db, driver, 8, false); err != nil {
				t.Fatal(err)
			}
			assertIndex(true)
			if err := Migrate(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
			assertIndex(false)
		})
	}
}
