package storage

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/changeset"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"go.uber.org/zap"
)

func TestExportReplayMatchesLegacy(t *testing.T) {
	replay, err := changeset.NewReplay("")
	if err != nil {
		t.Fatal(err)
	}
	progress := exportProgress{replay: replay}
	batches := [][]collaboration.Edit{
		{
			{Changes: json.RawMessage(`[]`)},
			{Changes: json.RawMessage(`[[0,"a😀é","б"]]`), InputKind: "paste", ClientElapsedMS: new(int64(123)), InternalCopy: new(true)},
			{Changes: json.RawMessage(`[1,[2,"𐐷x"],3]`), InputKind: "typing"},
		},
		{
			{Changes: json.RawMessage(`[[1,"Q"],4,[2,""]]`), InputKind: "undo"},
			{Changes: json.RawMessage(`[5,[0,"😀"]]`), InputKind: "ime"},
		},
		{
			{Changes: json.RawMessage(`[[7]]`)},
			{Changes: json.RawMessage(`[[0,"z"]]`), InputKind: "unknown"},
		},
	}
	text, revision := "", int64(0)
	for i, edits := range batches {
		batch := collaboration.CanonicalEdit{BaseRevision: revision, LastRevision: revision + int64(len(edits)), Updates: edits}
		raw, err := json.Marshal(batch)
		if err != nil {
			t.Fatal(err)
		}
		event := export.Event{Seq: int64(i + 1), Type: acceptedEditEvent}
		want := event
		want.Updates, text = legacyExportUpdates(t, text, revision, edits)
		if err := progress.applyEdit(&event, raw); err != nil {
			t.Fatal(err)
		}
		revision = batch.LastRevision
		if !reflect.DeepEqual(event, want) || progress.replay.Text() != text || progress.revision != revision {
			t.Fatalf("batch %d differs from legacy export: got %+v, want %+v", i, event, want)
		}
	}
}

func legacyExportUpdates(t *testing.T, text string, revision int64, edits []collaboration.Edit) ([]export.Edit, string) {
	t.Helper()
	updates := make([]export.Edit, 0, len(edits))
	for _, edit := range edits {
		result, err := changeset.Apply(text, edit.Changes)
		if err != nil {
			t.Fatal(err)
		}
		text = result.Text
		revision++
		kind, source := edit.InputKind, "client"
		if kind == "" {
			kind, source = "unknown", "unspecified"
		}
		updates = append(updates, export.Edit{Revision: revision, Changes: result.Portable, InputKind: kind, InputKindSource: source})
	}
	return updates, text
}

func TestExportRejectsInconsistentFinalDocument(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for name, query := range map[string]string{
				"same length text": "UPDATE document_heads SET content='dog' WHERE room_id=$1",
				"language":         "UPDATE document_heads SET language='go' WHERE room_id=$1",
			} {
				t.Run(name, func(t *testing.T) {
					store, actor, room, _ := exportValidationFixture(t, driver)
					if _, err := store.ReadExport(t.Context(), actor); err != nil {
						t.Fatal(err)
					}
					// The text mutation preserves length to require exact replay
					// validation rather than a count-only check.
					if _, err := store.db.ExecContext(t.Context(), query, room); err != nil {
						t.Fatal(err)
					}
					if _, err := store.ReadExport(t.Context(), actor); !errors.Is(err, errDatabase) {
						t.Fatalf("inconsistent final document accepted: %v", err)
					}
				})
			}
		})
	}
}

func TestExportRejectsInvalidJournalRevisionRange(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, actor, room, event := exportValidationFixture(t, driver)
			var raw []byte
			if err := store.db.QueryRowContext(t.Context(), "SELECT payload FROM room_events WHERE room_id=$1 AND seq=$2", room, event).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var batch collaboration.CanonicalEdit
			if err := json.Unmarshal(raw, &batch); err != nil {
				t.Fatal(err)
			}
			batch.LastRevision++
			raw, err := json.Marshal(batch)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(t.Context(), "UPDATE room_events SET payload=$1 WHERE room_id=$2 AND seq=$3", string(raw), room, event); err != nil {
				t.Fatal(err)
			}
			if _, err := store.ReadExport(t.Context(), actor); !errors.Is(err, errDatabase) {
				t.Fatalf("inconsistent revision range accepted: %v", err)
			}
		})
	}
}

func TestExportAcrossArchivedEventPages(t *testing.T) {
	const batchSize = 40
	const revisions = batchSize * (exportPageSize + 1)
	store, actor := seedAnalyticsBenchmark(t, 4096, revisions)
	if _, _, err := store.CloseRoom(t.Context(), actor); err != nil {
		t.Fatal(err)
	}
	before, err := store.ReadExport(t.Context(), actor)
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Events) <= exportPageSize {
		t.Fatal("fixture did not cross the export page boundary")
	}
	drainArchive(t, store, config.Archive{
		Events: true, Snapshots: true, StepsPerSweep: 1,
		BlockBytes: 65536, BlockEvents: 32, SnapshotMinBytes: 64, MinSavingsPercent: 1,
	})
	if countArchive(t, store.db, countBlocks, before.RoomID) == 0 {
		t.Fatal("fixture did not archive event payloads")
	}
	after, err := store.ReadExport(t.Context(), actor)
	if err != nil {
		t.Fatal(err)
	}
	before.ExportedAt, after.ExportedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("archiving changed the portable export")
	}
	checkPortableExport(t, after)
}

func exportValidationFixture(t *testing.T, driver string) (*Rooms, collaboration.Actor, string, int64) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	input := roomInput("export-validation-" + newUUID(time.Now()))
	room, err := store.Create(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
	_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := collaboration.NewService(store).PushBatch(t.Context(), actor, editRequest(client, `[[0,"cat"]]`))
	if err != nil {
		t.Fatal(err)
	}
	return store, actor, room.ID, receipt.EventSeq
}
