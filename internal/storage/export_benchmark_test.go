package storage

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/export"
)

// Reuse the analytics fixture for a direct comparison: the first revision
// inserts the document; later revisions replace its last ASCII character.
// Each operation excludes fixture creation, HTTP and network transfer.
func BenchmarkHistoryExport(b *testing.B) {
	benchmarkHistoryExport(b, "sqlite")
}

func BenchmarkHistoryExportPostgres(b *testing.B) {
	benchmarkHistoryExport(b, "postgres")
}

func benchmarkHistoryExport(b *testing.B, driver string) {
	b.Helper()
	for _, size := range []int{4 * 1024, 240 * 1024} {
		for _, revisions := range []int{1000, 20000} {
			b.Run(fmt.Sprintf("bytes=%d/revisions=%d", size, revisions), func(b *testing.B) {
				store, actor := seedAnalyticsBenchmarkDriver(b, driver, size, revisions)
				want := strings.Repeat("a", size-1) + "b"
				for _, mode := range []string{"read", "json", "full"} {
					b.Run(mode, func(b *testing.B) {
						benchmarkExportMode(b, store, actor, want, revisions, mode)
					})
				}
			})
		}
	}
}

func benchmarkExportMode(b *testing.B, store *Rooms, actor collaboration.Actor, want string, revisions int, mode string) {
	b.Helper()
	var prepared export.Cut
	{
		var err error
		prepared, err = store.ReadExport(b.Context(), actor)
		if err != nil {
			b.Fatal(err)
		}
		verifyExportBenchmark(b, prepared, want, revisions)
	}
	if mode != "json" {
		prepared = export.Cut{}
	}
	b.ReportAllocs()
	for b.Loop() {
		cut := prepared
		if mode != "json" {
			var err error
			cut, err = store.ReadExport(b.Context(), actor)
			if err != nil {
				b.Fatal(err)
			}
		}
		if mode != "read" {
			var out exportByteCounter
			if err := export.Write(b.Context(), &out, cut); err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(out.bytes), "output-B/op")
		}
		// No result survives into the next request. The JSON-only
		// benchmark intentionally retains its prepared cut.
		runtime.KeepAlive(cut)
	}
}

func verifyExportBenchmark(tb testing.TB, cut export.Cut, want string, revisions int) {
	tb.Helper()
	if cut.Final.Text != want || cut.Final.Revision != int64(revisions) || cut.Initial.Text != "" {
		tb.Fatal("incorrect exported document boundary")
	}
	count := int64(0)
	for _, event := range cut.Events {
		for _, update := range event.Updates {
			count++
			if len(update.Changes) != 1 {
				tb.Fatal("incorrect portable edit count")
			}
			op := update.Changes[0]
			if count == 1 {
				if op.From != 0 || op.To != 0 || op.Insert != strings.Repeat("a", len(want)) {
					tb.Fatal("incorrect initial paste")
				}
			} else {
				expected := "a"
				if count%2 == 0 {
					expected = "b"
				}
				if op.From != len(want)-1 || op.To != len(want) || op.Insert != expected {
					tb.Fatal("incorrect replay replacement")
				}
			}
			if update.Revision != count {
				tb.Fatal("incorrect exported revision sequence")
			}
		}
	}
	if count != int64(revisions) {
		tb.Fatalf("export has %d updates, want %d", count, revisions)
	}
}

type exportByteCounter struct{ bytes int64 }

func (w *exportByteCounter) Write(p []byte) (int, error) {
	w.bytes += int64(len(p))
	return len(p), nil
}

// This diagnostic includes forced GC and is not a latency benchmark. Retained
// bytes measure the extra live Go heap while the exported Cut remains reachable.
func BenchmarkHistoryExportRetained(b *testing.B) {
	for _, revisions := range []int{1000, 20000} {
		for _, detached := range []bool{false, true} {
			b.Run(fmt.Sprintf("revisions=%d/detached=%t", revisions, detached), func(b *testing.B) {
				benchmarkExportRetained(b, revisions, detached)
			})
		}
	}
}

func benchmarkExportRetained(b *testing.B, revisions int, detached bool) {
	b.Helper()
	store, actor := seedAnalyticsBenchmark(b, 240*1024, revisions)
	b.ReportAllocs()
	for b.Loop() {
		// Two cycles also flush sync.Pool caches left by fixture migrations.
		runtime.GC()
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		cut, err := store.ReadExport(b.Context(), actor)
		if err != nil {
			b.Fatal(err)
		}
		if detached {
			detachExportInserts(&cut)
		}
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&after)
		b.ReportMetric(float64(after.HeapAlloc)-float64(before.HeapAlloc), "retained-B/op")
		var out exportByteCounter
		if err := export.Write(b.Context(), &out, cut); err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(out.bytes), "output-B/op")
		runtime.KeepAlive(cut)
	}
}

// Diagnostic only: changing the backing allocations must not change the export.
func detachExportInserts(cut *export.Cut) {
	for i := range cut.Events {
		for j := range cut.Events[i].Updates {
			for k := range cut.Events[i].Updates[j].Changes {
				op := &cut.Events[i].Updates[j].Changes[k]
				op.Insert = strings.Clone(op.Insert)
			}
		}
	}
}
