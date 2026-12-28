package storage

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

func cacheFixtureConfig(enabled bool) config.AnalyticsCache {
	return config.AnalyticsCache{Enabled: enabled, MaxMemoryBytes: 10000000, IdleTTL: 10 * time.Minute, OverviewTTL: 5 * time.Second}
}

func TestAnalyticsCacheConcurrentAndBounded(t *testing.T) {
	store, actor := seedAnalyticsBenchmark(t, 4096, 1000)
	query := history.Query{View: history.AnalyticsView, MaxPoints: 80}
	raw, err := store.ReviewHistory(t.Context(), actor, query)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	store.ConfigureAnalyticsCache(cacheFixtureConfig(true))
	var group sync.WaitGroup
	for range 10 {
		group.Go(func() {
			view, err := store.ReviewHistory(t.Context(), actor, query)
			if err != nil {
				t.Error(err)
				return
			}
			data, err := json.Marshal(view)
			if err != nil || string(data) != string(expected) {
				t.Error("cache changed exact cut")
			}
		})
	}
	group.Wait()
	stats := store.AnalyticsCacheStats()
	if stats.Builds != 1 || stats.Hits != 9 {
		t.Fatalf("cache sharing %+v", stats)
	}
	cache := store.analyticsCache
	for i := range 160 {
		cache.put(fmt.Sprint(i), time.Now(), 0, strings.Repeat("x", 100000))
	}
	stats = store.AnalyticsCacheStats()
	if stats.Bytes > 10000000 || stats.Evictions == 0 {
		t.Fatalf("cache budget %+v", stats)
	}
	cache.put("oversized", time.Now(), 0, strings.Repeat("x", 2000000))
	if store.AnalyticsCacheStats().Rejected == 0 {
		t.Fatal("oversized item retained")
	}
	store.ExpireAnalyticsCache(time.Now().Add(time.Hour))
	if store.AnalyticsCacheStats().Bytes != 0 {
		t.Fatal("idle entries retained")
	}
}

func BenchmarkAnalyticsCache(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		b.Run(fmt.Sprintf("enabled=%t", enabled), func(b *testing.B) {
			store, actor := seedAnalyticsBenchmark(b, 245760, 20000)
			store.ConfigureAnalyticsCache(cacheFixtureConfig(enabled))
			query := history.Query{View: history.AnalyticsView, MaxPoints: 80}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := store.ReviewHistory(b.Context(), actor, query); err != nil {
					b.Fatal(err)
				}
			}
			stats := store.AnalyticsCacheStats()
			b.ReportMetric(float64(stats.Hits), "hits")
			b.ReportMetric(float64(stats.Builds), "builds")
			b.ReportMetric(float64(stats.Bytes), "retained-bytes")
		})
	}
}

// Different canonical cuts model sustained edits between exact history polls.
// Seeded events contain 40 revisions per batch, so every request advances a
// complete accepted batch without changing the benchmark fixture.
func BenchmarkAnalyticsCacheAdvancingCut(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		b.Run(fmt.Sprintf("enabled=%t", enabled), func(b *testing.B) {
			store, actor := seedAnalyticsBenchmark(b, 245760, 20000)
			store.ConfigureAnalyticsCache(cacheFixtureConfig(enabled))
			cut := int64(490)
			query := history.Query{View: history.AnalyticsView, MaxPoints: 80, Through: &cut}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := store.ReviewHistory(b.Context(), actor, query); err != nil {
					b.Fatal(err)
				}
				cut++
				if cut > 501 {
					cut = 490
				}
			}
			stats := store.AnalyticsCacheStats()
			b.ReportMetric(float64(stats.Hits), "hits")
			b.ReportMetric(float64(stats.Builds), "builds")
		})
	}
}
