package analytics

import (
	"fmt"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

// Facts are prepared outside the timer: these benchmarks isolate aggregation
// from SQL, decoding accepted changes and replaying document text.
func BenchmarkAnalytics(b *testing.B) {
	for _, count := range []int{1000, 20000} {
		b.Run(fmt.Sprintf("facts=%d", count), func(b *testing.B) {
			start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
			facts := make([]Fact, count)
			for i := range facts {
				facts[i] = Fact{
					Revision: int64(i + 1), EventSeq: int64(i/40 + 2), At: start.Add(time.Duration(i/40) * time.Second),
					Client: "client", BatchID: fmt.Sprint(i / 40), Kind: "typing", Delivery: "live",
					Added: 1, Deleted: 1, Before: 240 * 1024, After: 240 * 1024,
					ElapsedMS: new(int64(i * 100)),
				}
			}
			end := facts[len(facts)-1].At
			policy := settings.DefaultPolicy().Analytics.WithTimelineDefaults()
			methods := []struct {
				name string
				want int
				run  func() int
			}{
				{"EditSeries", int(end.Sub(start)/time.Minute) + 1, func() int { return len(EditSeries(facts, start, end, start, end, time.Minute, 500)) }},
				{"SizeSeries", 2, func() int { return len(SizeSeries(facts, start, end, SizePoint{CharCount: 240 * 1024}, 500)) }},
				{"Buckets", 500, func() int { return len(Buckets(facts, 500)) }},
				{"Markers", 0, func() int { return len(Markers(facts, policy)) }},
			}
			for _, method := range methods {
				b.Run(method.name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						if method.run() != method.want {
							b.Fatal("invalid result length")
						}
					}
				})
			}
		})
	}
}
