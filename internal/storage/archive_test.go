package storage

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func TestClosedRoomArchive(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			closed, id, client := archiveFixture(t, store, true)
			_, openID, _ := archiveFixture(t, store, false)
			before := archiveViews(t, store, closed, client)
			cfg := config.Archive{
				Events: true, Snapshots: true, StepsPerSweep: 1,
				BlockBytes: 2048, BlockEvents: 4, SnapshotMinBytes: 64, MinSavingsPercent: 15,
			}
			steps := drainArchive(t, store, cfg)
			if steps < 3 {
				t.Fatalf("expected resumable progress, got %d steps", steps)
			}
			assertArchiveStored(t, db, id, openID)
			assertArchiveViews(t, before, archiveViews(t, store, closed, client))
			assertArchiveRollback(t, db, store, driver, id)
			assertArchiveViews(t, before, archiveViews(t, store, closed, client))
			drainArchive(t, store, cfg)
			assertArchivePurge(t, db, store, closed.Alias, id)
		})
	}
}

const (
	countBlocks              = "SELECT COUNT(*) FROM room_archive_blocks WHERE room_id=$1"
	countCompressedSnapshots = "SELECT COUNT(*) FROM snapshots WHERE room_id=$1 AND archived_size IS NOT NULL"
)

func countArchive(t *testing.T, db *sql.DB, q, id string) int {
	t.Helper()
	var count int
	if err := db.QueryRowContext(t.Context(), q, id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func assertArchiveStored(t *testing.T, db *sql.DB, closed, open string) {
	t.Helper()
	if countArchive(t, db, countBlocks, closed) < 2 || countArchive(t, db, countCompressedSnapshots, closed) < 2 {
		t.Fatal("fixture did not create multiple blocks and compressed snapshots")
	}
	if countArchive(t, db, countBlocks, open) != 0 || countArchive(t, db, countCompressedSnapshots, open) != 0 {
		t.Fatal("archive touched the open room")
	}
}

func assertArchiveRollback(t *testing.T, db *sql.DB, store *Rooms, driver, id string) {
	t.Helper()
	if err := MigrateTo(t.Context(), db, driver, 7, false); err == nil {
		t.Fatal("downgrade discarded archived data")
	}
	for range 2 {
		if err := store.RestoreArchive(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if countArchive(t, db, countBlocks, id) != 0 || countArchive(t, db, countCompressedSnapshots, id) != 0 {
		t.Fatal("restore left archived rows")
	}
	if err := MigrateTo(t.Context(), db, driver, 7, false); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(t.Context(), db, driver); err != nil {
		t.Fatal(err)
	}
}

func assertArchivePurge(t *testing.T, db *sql.DB, store *Rooms, alias, id string) {
	t.Helper()
	count, err := store.PurgeExpired(t.Context(), time.Now().Add(365*24*time.Hour), func(candidate string) bool { return candidate != alias })
	if err != nil || count != 1 {
		t.Fatalf("archive purge: deleted %d: %v", count, err)
	}
	if countArchive(t, db, countBlocks, id) != 0 ||
		countArchive(t, db, "SELECT COUNT(*) FROM room_archive_progress WHERE room_id=$1", id) != 0 {
		t.Fatal("purge left archived records")
	}
}

func archiveFixture(t *testing.T, store *Rooms, closeRoom bool) (collaboration.Actor, string, string) {
	t.Helper()
	ctx := t.Context()
	in := roomInput("archive-" + newUUID(time.Now()))
	in.Policy.History.SnapshotEveryRevisions = 2
	room, err := store.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
	_, client, err := store.Bootstrap(ctx, actor.Alias, actor.Token)
	if err != nil {
		t.Fatal(err)
	}
	svc := collaboration.NewService(store)
	paste := editRequest(client, fmt.Sprintf("[[0,%q]]", strings.Repeat("xyz", 2048)))
	paste.Updates[0].InputKind = "paste"
	if _, err := svc.PushBatch(ctx, actor, paste); err != nil {
		t.Fatal(err)
	}
	for rev := int64(1); rev < 17; rev += 2 {
		length := 6144 + rev - 1
		req := editRequest(client, fmt.Sprintf("[%d,[0,\"a\"]]", length))
		req.BaseRevision = rev
		raw := fmt.Sprintf("[%d,[0,\"b\"]]", length+1)
		req.Updates = append(req.Updates, collaboration.Edit{Changes: json.RawMessage(raw), InputKind: "typing", ClientElapsedMS: new(int64(0))})
		req.DeliveryHint = "live"
		if _, err := svc.PushBatch(ctx, actor, req); err != nil {
			t.Fatal(err)
		}
		if rev == 5 {
			account, err := svc.Document(ctx, actor)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SetLanguage(ctx, actor, "go", account.EventSeq); err != nil {
				t.Fatal(err)
			}
		}
	}
	if closeRoom {
		if _, _, err := store.CloseRoom(ctx, actor); err != nil {
			t.Fatal(err)
		}
	}
	return actor, room.ID, client
}

func archiveViews(t *testing.T, store *Rooms, actor collaboration.Actor, client string) []string {
	t.Helper()
	ctx := t.Context()
	var views []string
	appendJSON := func(value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		views = append(views, string(data))
	}
	queries := append(make([]history.Query, 0, 23),
		history.Query{View: history.EventsView, After: 3, Limit: 4},
		history.Query{View: history.RevisionsView, After: 2, Limit: 12},
		history.Query{View: history.GroupsView, Limit: 50},
		history.Query{View: history.DiffView, FromRevision: 2, Revision: 13},
		history.Query{View: history.AnalyticsView, MaxPoints: 40},
	)
	for rev := range 18 {
		queries = append(queries, history.Query{View: history.RevisionView, Revision: int64(rev)})
	}
	for _, query := range queries {
		view, err := store.ReviewHistory(ctx, actor, query)
		if err != nil {
			t.Fatalf("view %v: %v", query.View, err)
		}
		appendJSON(view)
	}
	for after := int64(1); after < 11; after += 3 {
		page, err := store.ReadSync(ctx, actor, client, after, 3)
		if err != nil {
			t.Fatal(err)
		}
		appendJSON(page)
	}
	cut, err := store.ReadExport(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	cut.ExportedAt = time.Time{}
	appendJSON(cut)
	return views
}

func assertArchiveViews(t *testing.T, before, after []string) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatal("different number of views")
	}
	for i, view := range before {
		if view != after[i] {
			t.Fatalf("archive changed view %d", i)
		}
	}
}

func drainArchive(t *testing.T, store *Rooms, cfg config.Archive) int {
	t.Helper()
	for step := range 40 {
		count, err := store.ArchiveClosed(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			return step
		}
	}
	t.Fatal("archive did not reach completion")
	return 0
}

func TestArchiveCodecRejectsCorruptData(t *testing.T) {
	payload, err := appendArchiveEvent([]byte{archiveFormat}, 6, []byte(strings.Repeat("x", 1000)))
	if err != nil {
		t.Fatal(err)
	}
	blob, err := archiveCompress(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeArchiveBlock(6, 6, blob, len(payload)); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		first, last int64
		blob        []byte
		size        int
	}{
		{6, 6, blob, archiveLimit + 1},
		{6, 6, blob, len(payload) - 1},
		{6, 6, blob[:len(blob)-2], len(payload)},
		{6, 6, append(append([]byte(nil), blob...), 0), len(payload)},
		{7, 7, blob, len(payload)},
		{6, 7, blob, len(payload)},
	} {
		if _, err := decodeArchiveBlock(test.first, test.last, test.blob, test.size); err == nil {
			t.Fatal("accepted corrupt archive")
		}
	}
}
