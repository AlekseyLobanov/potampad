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
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func TestClosedRoomArchive(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openFreshRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			closed, id, client := archiveFixture(t, store, true)
			_, openID, _ := archiveFixture(t, store, false)
			before, beforeCut := archiveViews(t, store, closed, client)
			cfg := config.Archive{
				Events: true, Snapshots: true, StepsPerSweep: 1,
				BlockBytes: 2048, BlockEvents: 4, SnapshotMinBytes: 64, MinSavingsPercent: 15,
			}
			steps := drainArchive(t, store, cfg)
			if steps < 3 {
				t.Fatalf("expected resumable progress, got %d steps", steps)
			}
			assertArchiveStored(t, db, id, openID)
			after, afterCut := archiveViews(t, store, closed, client)
			assertArchiveViews(t, before, after)
			assertArchiveCut(t, beforeCut, afterCut)
			assertArchiveRollback(t, db, store, driver, id)
			restored, restoredCut := archiveViews(t, store, closed, client)
			assertArchiveViews(t, before, restored)
			// Schema 7 predates the review sequence. Migration 10 removes it on
			// downgrade and initializes it to zero again on upgrade. All other
			// data in this fixture must still match, including recorded dates.
			if beforeCut.Boundary.ReviewSeq == 0 || restoredCut.Boundary.ReviewSeq != 0 || restoredCut.Review.Review != 0 {
				t.Fatal("unexpected review sequence across schema downgrade")
			}
			beforeCut.Boundary.ReviewSeq, beforeCut.Review.Review = 0, 0
			assertArchiveCut(t, beforeCut, restoredCut)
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

func archiveViews(t *testing.T, store *Rooms, actor collaboration.Actor, client string) ([]string, export.Cut) {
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
	return views, cut
}

func assertArchiveCut(t *testing.T, before, after export.Cut) {
	t.Helper()
	old, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	current, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	if string(old) != string(current) {
		t.Fatal("archive changed the portable history")
	}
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

func TestArchiveDowngradeWaitsForWriter(t *testing.T) {
	db := openFreshRoomContractDB(t, "postgres")
	store := NewRooms("postgres", zap.NewNop(), db)
	_, room, _ := archiveFixture(t, store, true)
	tx, err := store.beginWrite(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := store.lockRoom(t.Context(), tx, room); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- MigrateTo(t.Context(), db, "postgres", 7, false) }()
	waitForArchiveMigrationLock(t, db, done)
	cfg := config.Archive{SnapshotMinBytes: 64, MinSavingsPercent: 15}
	if _, _, err := archiveSnapshot(t.Context(), tx, cfg, room, 1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("downgrade succeeded after the archive writer committed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("downgrade did not finish")
	}
	if countArchive(t, db, countCompressedSnapshots, room) != 1 {
		t.Fatal("downgrade did not preserve the concurrent snapshot")
	}
}

func waitForArchiveMigrationLock(t *testing.T, db *sql.DB, done <-chan error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("migration ended while archive transaction was open: %v", err)
		default:
		}
		var waiting bool
		if err := db.QueryRowContext(t.Context(), `
SELECT EXISTS(SELECT 1 FROM pg_locks
WHERE relation='rooms'::regclass AND mode='AccessExclusiveLock' AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("migration did not lock rooms before checking archived rows")
}
