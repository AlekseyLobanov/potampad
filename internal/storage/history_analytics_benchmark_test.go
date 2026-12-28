package storage

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

// BenchmarkHistoryAnalytics measures one complete storage request, including
// authorization and SQL reads, but excluding fixture creation and HTTP/JSON.
func BenchmarkHistoryAnalytics(b *testing.B) {
	benchmarkHistoryAnalytics(b, "sqlite")
}

func BenchmarkHistoryAnalyticsPostgres(b *testing.B) {
	benchmarkHistoryAnalytics(b, "postgres")
}

func benchmarkHistoryAnalytics(b *testing.B, driver string) {
	b.Helper()
	for _, size := range []int{4 * 1024, 240 * 1024} {
		for _, revisions := range []int{1000, 20000} {
			b.Run(fmt.Sprintf("bytes=%d/revisions=%d", size, revisions), func(b *testing.B) {
				store, actor := seedAnalyticsBenchmarkDriver(b, driver, size, revisions)
				query := history.Query{View: history.AnalyticsView, MaxPoints: 500}
				b.ReportAllocs()
				for b.Loop() {
					raw, err := store.ReviewHistory(b.Context(), actor, query)
					if err != nil {
						b.Fatal(err)
					}
					view := raw.(analyticsResponse)
					if len(view.Size) == 0 || view.Size[len(view.Size)-1].CharCount != size {
						b.Fatal("incorrect final document size")
					}
					added, deleted := 0, 0
					for _, bucket := range view.Buckets {
						added += bucket.Added
						deleted += bucket.Deleted
					}
					if added != size+revisions-1 || deleted != revisions-1 {
						b.Fatalf("incorrect edit totals: added=%d deleted=%d", added, deleted)
					}
				}
			})
		}
	}
}

// Seed canonical events directly so profiling does not include 20,000 document
// rewrites during fixture creation. The first revision pastes an ASCII document;
// subsequent revisions replace its last character, keeping its byte size fixed.
// Batches contain 40 revisions and have deterministic timestamps one second apart.
func seedAnalyticsBenchmark(tb testing.TB, size, revisions int) (*Rooms, collaboration.Actor) {
	tb.Helper()
	return seedAnalyticsBenchmarkDriver(tb, "sqlite", size, revisions)
}

func seedAnalyticsBenchmarkDriver(tb testing.TB, driver string, size, revisions int) (*Rooms, collaboration.Actor) {
	tb.Helper()
	ctx := tb.Context()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(tb, driver))
	verifyBenchmarkDriver(tb, store)
	input := roomInput("analytics-benchmark")
	if _, err := store.Create(ctx, input); err != nil {
		tb.Fatal(err)
	}
	actor := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
	_, client, err := store.Bootstrap(ctx, actor.Alias, actor.Token)
	if err != nil {
		tb.Fatal(err)
	}
	tx, err := store.beginWrite(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	state, err := store.writeAccount(ctx, tx, actor)
	if err != nil {
		tb.Fatal(err)
	}
	text := strings.Repeat("a", size)
	paste, err := json.Marshal([]any{[]any{0, text}})
	if err != nil {
		tb.Fatal(err)
	}
	var receipt collaboration.Receipt
	for base := 0; base < revisions; base += 40 {
		id := fmt.Sprintf("00000000-0000-7000-8000-%012x", base)
		receipt = collaboration.Receipt{
			BatchID: id, ClientID: client, OriginalBaseRevision: int64(base), BaseRevision: int64(base),
			LastRevision: int64(min(base+40, revisions)), EventSeq: int64(base/40 + 2),
		}
		event := collaboration.CanonicalEdit{
			BaseRevision: receipt.BaseRevision, LastRevision: receipt.LastRevision, ClientID: client,
			ParticipantID: state.Session.ParticipantID, BatchID: id, DeliveryHint: "live",
		}
		for revision := base; revision < int(receipt.LastRevision); revision++ {
			edit := collaboration.Edit{
				Changes:   json.RawMessage(fmt.Sprintf(`[%d,[1,"%s"]]`, size-1, []string{"a", "b"}[revision%2])),
				InputKind: "typing", ClientElapsedMS: new(int64(revision * 100)),
			}
			if revision == 0 {
				edit.Changes, edit.InputKind = paste, "paste"
			}
			event.Updates = append(event.Updates, edit)
		}
		at := state.Room.CreatedAt.Add(time.Duration(base/40+1) * time.Second)
		if err := store.appendEvent(ctx, tx, state, receipt.EventSeq, acceptedEditEvent, event, at); err != nil {
			tb.Fatal(err)
		}
		var batch collaboration.Batch
		batch.ClientID, batch.BatchID = client, id
		totals := editTotals{chars: size, units: size, bytes: size, lines: 1}
		totals.added, totals.deleted = len(event.Updates), len(event.Updates)
		if base == 0 {
			totals.added += size - 1
			totals.deleted--
		}
		if err := insertEditBatch(ctx, tx, state.Room.ID, batch, receipt, totals); err != nil {
			tb.Fatal(err)
		}
	}
	if (revisions-1)%2 == 1 {
		text = text[:size-1] + "b"
	}
	if err := store.updateHead(ctx, tx, state.Room.ID, text, receipt, editTotals{chars: size, units: size, bytes: size, lines: 1}, state.Room.CreatedAt); err != nil {
		tb.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	return store, actor
}
