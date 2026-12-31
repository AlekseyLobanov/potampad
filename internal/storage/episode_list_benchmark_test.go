package storage

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func BenchmarkEpisodeList(b *testing.B) {
	benchmarkEpisodeList(b, "sqlite")
}

func BenchmarkEpisodeListPostgres(b *testing.B) {
	benchmarkEpisodeList(b, "postgres")
}

func benchmarkEpisodeList(b *testing.B, driver string) {
	b.Helper()
	for _, revisions := range []int{50, 1000, 8000} {
		b.Run(fmt.Sprintf("rows=%d", revisions), func(b *testing.B) {
			store, actor := seedEpisodeListBenchmark(b, driver, revisions)
			for _, enabled := range []bool{false, true} {
				b.Run(fmt.Sprintf("cache=%t", enabled), func(b *testing.B) {
					store.ConfigureAnalyticsCache(cacheFixtureConfig(enabled))
					query := history.Query{View: history.ReviewListView, Detail: "episodes", Filter: "edit", Limit: 50, ListVersion: true}
					raw, err := store.ReviewHistory(b.Context(), actor, query)
					if err != nil || len(raw.(ReviewPage).Items) == 0 {
						b.Fatalf("prepare episode list: %v", err)
					}
					b.ReportAllocs()
					for b.Loop() {
						if _, err := store.ReviewHistory(b.Context(), actor, query); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		})
	}
}

func BenchmarkEpisodeListAdvancingCut(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		b.Run(driver, func(b *testing.B) {
			const revisions = 8000
			store, actor := seedEpisodeListBenchmark(b, driver, revisions)
			document, err := collaboration.NewService(store).Document(b.Context(), actor)
			if err != nil {
				b.Fatal(err)
			}
			const cuts = 20
			start := document.EventSeq - cuts
			cut := start
			query := history.Query{View: history.ReviewListView, Detail: "episodes", Filter: "edit", Limit: 50, ListVersion: true, Through: &cut}
			prime := func() {
				cut = start
				store.ConfigureAnalyticsCache(cacheFixtureConfig(true))
				if _, err := store.ReviewHistory(b.Context(), actor, query); err != nil {
					b.Fatal(err)
				}
			}
			prime()
			b.ReportAllocs()
			for b.Loop() {
				if cut == document.EventSeq {
					// Restart a forward-only sequence without timing the cold
					// cache reset or its initial replay.
					b.StopTimer()
					prime()
					b.StartTimer()
				}
				cut++
				if _, err := store.ReviewHistory(b.Context(), actor, query); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Use a generated multi-line document and repeated edits near either end.
// This tests the real query path with multiple temporal merge candidates.
func seedEpisodeListBenchmark(tb testing.TB, driver string, revisions int) (*Rooms, collaboration.Actor) {
	tb.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(tb, driver))
	verifyBenchmarkDriver(tb, store)
	ctx := tb.Context()
	input := roomInput("episode-list-benchmark")
	if _, err := store.Create(ctx, input); err != nil {
		tb.Fatal(err)
	}
	actor := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
	_, client, err := store.Bootstrap(ctx, actor.Alias, actor.Token)
	if err != nil {
		tb.Fatal(err)
	}
	svc := collaboration.NewService(store)
	lines := strings.Repeat("synthetic line of code\n", 200)
	insert := []any{0}
	for line := range strings.SplitSeq(lines, "\n") {
		insert = append(insert, line)
	}
	encoded, err := json.Marshal([]any{insert})
	if err != nil {
		tb.Fatal(err)
	}
	first := editRequest(client, string(encoded))
	first.Updates[0].InputKind = "paste"
	if _, err := svc.PushBatch(ctx, actor, first); err != nil {
		tb.Fatal(err)
	}
	for start := 1; start < revisions; start += 40 {
		batch := editRequest(client, `[]`)
		batch.BaseRevision, batch.Updates = int64(start), nil
		for rev := start; rev < min(revisions, start+40); rev++ {
			size := len(lines) + rev - 1
			raw := fmt.Sprintf(`[%d,[0,"a"]]`, size)
			if rev/12%2 == 0 {
				raw = fmt.Sprintf(`[[0,"b"],%d]`, size)
			}
			batch.Updates = append(batch.Updates, collaboration.Edit{Changes: json.RawMessage(raw), InputKind: "typing"})
		}
		if _, err := svc.PushBatch(ctx, actor, batch); err != nil {
			tb.Fatal(err)
		}
	}
	return store, actor
}
