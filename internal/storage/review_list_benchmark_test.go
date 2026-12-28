package storage

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func BenchmarkReviewListVersion(b *testing.B) {
	benchmarkReviewListVersion(b, "sqlite")
}

func BenchmarkReviewListVersionPostgres(b *testing.B) {
	benchmarkReviewListVersion(b, "postgres")
}

func benchmarkReviewListVersion(b *testing.B, driver string) {
	b.Helper()
	for _, revisions := range []int{50, 1000, 8000} {
		b.Run(fmt.Sprintf("rows=%d", revisions), func(b *testing.B) {
			store, actor := seedReviewListBenchmarkDriver(b, driver, revisions)
			first := history.Query{View: history.ReviewListView, Detail: "revisions", Limit: 50, CompactRuns: true}
			benchmarkReviewListRequest(b, "head", store, actor, first)
			if revisions != 8000 {
				return
			}
			raw, err := store.ReviewHistory(b.Context(), actor, first)
			if err != nil {
				b.Fatal(err)
			}
			head := raw.(ReviewPage)
			first.Through, first.ThroughReview = &head.Event, &head.Review
			more := first
			more.After = head.Next
			benchmarkReviewListRequest(b, "continuation", store, actor, more)
			first.AnchorItem = "4000"
			benchmarkReviewListRequest(b, "window", store, actor, first)
		})
	}
}

func benchmarkReviewListRequest(b *testing.B, name string, store *Rooms, actor collaboration.Actor, q history.Query) {
	b.Helper()
	for _, version := range []bool{false, true} {
		b.Run(fmt.Sprintf("%s/version=%t", name, version), func(b *testing.B) {
			query := q
			query.ListVersion = version
			raw, err := store.ReviewHistory(b.Context(), actor, query)
			if err != nil {
				b.Fatal(err)
			}
			page := raw.(ReviewPage)
			if len(page.Items) == 0 || (page.ListVersion != "") != version || (page.HasMore && page.Next == 0) {
				b.Fatal("invalid review page")
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := store.ReviewHistory(b.Context(), actor, query); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func seedReviewListBenchmark(b *testing.B, revisions int) (*Rooms, collaboration.Actor) {
	b.Helper()
	return seedReviewListBenchmarkDriver(b, "sqlite", revisions)
}

func seedReviewListBenchmarkDriver(b *testing.B, driver string, revisions int) (*Rooms, collaboration.Actor) {
	b.Helper()
	ctx := b.Context()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(b, driver))
	verifyBenchmarkDriver(b, store)
	input := roomInput("history-list-benchmark")
	if _, err := store.Create(ctx, input); err != nil {
		b.Fatal(err)
	}
	actor := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
	_, client, err := store.Bootstrap(ctx, actor.Alias, actor.Token)
	if err != nil {
		b.Fatal(err)
	}
	edits := collaboration.NewService(store)
	const batchSize = 40
	for start := 0; start < revisions; start += batchSize {
		batch := editRequest(client, `[[0,"a"]]`)
		batch.BaseRevision = int64(start)
		batch.Updates = nil
		for rev := start; rev < min(revisions, start+batchSize); rev++ {
			change := fmt.Sprintf(`[%d,[0,"a"]]`, rev)
			if rev == 0 {
				change = `[[0,"a"]]`
			}
			batch.Updates = append(batch.Updates, collaboration.Edit{Changes: json.RawMessage(change), InputKind: "typing"})
		}
		if _, err := edits.PushBatch(ctx, actor, batch); err != nil {
			b.Fatal(err)
		}
	}
	return store, actor
}

func BenchmarkReviewListVersionEncoding(b *testing.B) {
	for _, count := range []int{50, 1000, 8000} {
		b.Run(fmt.Sprintf("rows=%d", count), func(b *testing.B) {
			items := make([]ReviewItem, count)
			at := time.Date(2026, 12, 22, 18, 30, 0, 0, time.UTC)
			for i := range items {
				items[i] = ReviewItem{
					Kind: feedEdit, At: at.Add(time.Duration(i) * time.Microsecond),
					Event: int64(i/40 + 1), Revision: &history.Revision{Number: int64(i + 1)},
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := filteredReviewVersion(items, true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Compare the original per-page version calculation with requesting it only
// on the head and carrying it forward for same-cut pages.
func BenchmarkReviewListVersionSequence(b *testing.B) {
	store, actor := seedReviewListBenchmark(b, 8000)
	for _, mode := range []string{"none", "head", "all"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				query := history.Query{
					View: history.ReviewListView, Detail: "revisions", Limit: 50,
					CompactRuns: true, ListVersion: mode != "none",
				}
				raw, err := store.ReviewHistory(b.Context(), actor, query)
				if err != nil {
					b.Fatal(err)
				}
				head := raw.(ReviewPage)
				query.Through, query.ThroughReview = &head.Event, &head.Review
				query.After, query.ListVersion = head.Next, mode == "all"
				if _, err := store.ReviewHistory(b.Context(), actor, query); err != nil {
					b.Fatal(err)
				}
				query.After, query.AnchorItem = 0, "4000"
				if _, err := store.ReviewHistory(b.Context(), actor, query); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
