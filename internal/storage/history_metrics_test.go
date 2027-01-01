package storage

import (
	"database/sql"
	"encoding/json"
	"reflect"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/analytics"
	"github.com/AlekseyLobanov/potampad/internal/changeset"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func TestReviewMetricsMatchTextReplay(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			input := roomInput("metrics-replay")
			input.Policy.History.SnapshotEveryRevisions = 2
			if _, err := store.Create(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
			_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
			if err != nil {
				t.Fatal(err)
			}
			service := collaboration.NewService(store)
			batches := [][]string{
				{`[]`},
				{`[[0,"a😀é","б"]]`, `[1,[2,"𐐷x"],3]`},
				{`[[1,"Q"],4,[2,""]]`, `[5,[0,"😀"]]`},
				{`[[7]]`, `[[0,"z"]]`},
			}
			base := int64(0)
			for _, batch := range batches {
				request := editRequest(client, batch[0])
				request.BaseRevision = base
				request.DeliveryHint = "backlog"
				request.Updates[0].InputKind = "paste"
				request.Updates[0].ClientElapsedMS = new(int64(123))
				request.Updates[0].InternalCopy = new(true)
				for _, raw := range batch[1:] {
					request.Updates = append(request.Updates, collaboration.Edit{Changes: json.RawMessage(raw), InputKind: "typing"})
				}
				if _, err := service.PushBatch(t.Context(), actor, request); err != nil {
					t.Fatal(err)
				}
				base += int64(len(batch))
			}
			assertReviewMetrics(t, store, actor)
			if _, _, err := store.CloseRoom(t.Context(), actor); err != nil {
				t.Fatal(err)
			}
			assertReviewMetrics(t, store, actor)
			drainArchive(t, store, config.Archive{
				Events: true, Snapshots: true, StepsPerSweep: 1,
				BlockBytes: 2048, BlockEvents: 2, SnapshotMinBytes: 1, MinSavingsPercent: 1,
			})
			assertReviewMetrics(t, store, actor)
		})
	}
}

func TestReviewMetricsAcrossArchivePages(t *testing.T) {
	const revisions = 2*archiveReadRevisions + 1
	store, actor := seedAnalyticsBenchmark(t, 4096, revisions)
	if _, _, err := store.CloseRoom(t.Context(), actor); err != nil {
		t.Fatal(err)
	}
	drainArchive(t, store, config.Archive{
		Events: true, StepsPerSweep: 1, BlockBytes: 16384, BlockEvents: 4, MinSavingsPercent: 1,
	})
	tx, err := store.beginRead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	cut, err := store.reviewCut(t.Context(), tx, actor, nil)
	if err != nil {
		t.Fatal(err)
	}
	if countArchive(t, store.db, countBlocks, cut.state.Room.ID) == 0 {
		t.Fatal("fixture did not archive event payloads")
	}
	for _, after := range []int64{0, 1, archiveReadRevisions - 1} {
		got, err := reviewFacts(t.Context(), tx, cut, after, revisions)
		if err != nil {
			t.Fatal(err)
		}
		want := referenceReviewFacts(t, tx, cut, after, revisions)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("metrics differ after revision %d across archive pages", after)
		}
	}
}

func assertReviewMetrics(t *testing.T, store *Rooms, actor collaboration.Actor) {
	t.Helper()
	ctx := t.Context()
	tx, err := store.beginRead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, through := range []*int64{nil, new(int64(2)), new(int64(3))} {
		cut, err := store.reviewCut(ctx, tx, actor, through)
		if err != nil {
			t.Fatal(err)
		}
		for after := int64(0); after <= cut.revision; after++ {
			for last := after; last <= cut.revision; last++ {
				got, err := reviewFacts(ctx, tx, cut, after, last)
				if err != nil {
					t.Fatal(err)
				}
				want := referenceReviewFacts(t, tx, cut, after, last)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("cut %d range (%d,%d]: got %+v, want %+v", cut.event, after, last, got, want)
				}
			}
		}
		bounds, err := readTimelineActivity(ctx, tx, cut)
		if err != nil {
			t.Fatal(err)
		}
		var wantFirst time.Time
		for _, revision := range referenceReviewFacts(t, tx, cut, 0, cut.revision) {
			if revision.fact.Added != 0 || revision.fact.Deleted != 0 {
				wantFirst = revision.fact.At
				break
			}
		}
		if !bounds.first.Equal(wantFirst) {
			t.Fatalf("first substantive edit: got %v, want %v", bounds.first, wantFirst)
		}
	}
}

// Keep the previous text-based algorithm as an independent correctness oracle.
func referenceReviewFacts(t *testing.T, tx *sql.Tx, cut historyCut, after, through int64) []revisionFact {
	t.Helper()
	ctx := t.Context()
	text, err := revisionText(ctx, tx, cut, after)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := loadEventArchive(ctx, tx, cut.state.Room.Status == access.ClosedStatus,
		cut.state.Room.ID, after, through, archiveByRevision)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := tx.QueryContext(ctx, `
SELECT b.base_revision,b.client_id,b.batch_id,e.seq,e.participant_id,e.recorded_at,e.payload,e.archive_first
FROM edit_batches b JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
WHERE b.room_id=$1 AND b.last_revision>$2 AND b.base_revision<$3 ORDER BY b.base_revision`, cut.state.Room.ID, after, through)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var facts []revisionFact
	for rows.Next() {
		batch, err := readRevisionBatch(rows, archive)
		if err != nil {
			t.Fatal(err)
		}
		for i, edit := range batch.edits {
			rev := batch.base + int64(i) + 1
			if rev <= after || rev > through {
				continue
			}
			result, err := changeset.Apply(text, edit.Changes)
			if err != nil {
				t.Fatal(err)
			}
			facts = append(facts, revisionFact{
				revision: history.Revision{Number: rev, EventSeq: batch.event, Author: batch.author, RecordedAt: batch.at, Added: result.Added, Deleted: result.Deleted},
				fact: analytics.Fact{
					Revision: rev, EventSeq: batch.event, At: batch.at, Client: batch.client, BatchID: batch.id,
					Kind: edit.InputKind, Delivery: batch.delivery, ElapsedMS: edit.ClientElapsedMS, Added: result.Added, Deleted: result.Deleted,
					Before: utf8.RuneCountInString(text), After: utf8.RuneCountInString(result.Text), InternalCopy: edit.InternalCopy != nil && *edit.InternalCopy,
				},
			})
			text = result.Text
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return facts
}
