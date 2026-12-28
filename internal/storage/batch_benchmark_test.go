package storage

import (
	"fmt"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/export"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"go.uber.org/zap"
)

func verifyBenchmarkDriver(tb testing.TB, store *Rooms) {
	tb.Helper()
	if store.driver == "postgres" {
		var version string
		if err := store.db.QueryRowContext(tb.Context(), "SELECT version()").Scan(&version); err != nil {
			tb.Fatal(err)
		}
	}
}

func BenchmarkPushBatch(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, mode := range []string{"new", "retry", "snapshot", "sync"} {
			b.Run(driver+"/"+mode, func(b *testing.B) {
				benchmarkBatch(b, driver, mode)
			})
		}
	}
}

func benchmarkBatch(b *testing.B, driver, mode string) {
	b.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(b, driver))
	verifyBenchmarkDriver(b, store)
	svc := collaboration.NewService(store)
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		b.StopTimer()
		i++
		input := roomInput(fmt.Sprintf("batch-benchmark-%d", i))
		if mode == "snapshot" {
			input.Policy.History.SnapshotEveryRevisions = 1
		}
		room, err := store.Create(b.Context(), input)
		if err != nil {
			b.Fatal(err)
		}
		actor := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
		_, client, err := store.Bootstrap(b.Context(), actor.Alias, actor.Token)
		if err != nil {
			b.Fatal(err)
		}
		req := editRequest(client, `[[0,"x"]]`)
		if mode == "retry" || mode == "sync" {
			if _, err := svc.PushBatch(b.Context(), actor, req); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
		if mode == "sync" {
			page, err := svc.Sync(b.Context(), actor, client, 1, 100)
			b.StopTimer()
			if err != nil || len(page.Events) != 1 || page.Events[0].EventSeq != 2 {
				b.Fatal("invalid sync", err)
			}
		} else {
			receipt, err := svc.PushBatch(b.Context(), actor, req)
			b.StopTimer()
			if err != nil || receipt.LastRevision != 1 || receipt.EventSeq != 2 {
				b.Fatal("invalid receipt", err)
			}
		}
		head, err := svc.Document(b.Context(), actor)
		if err != nil || head.Text != "x" || head.Revision != 1 {
			b.Fatal("invalid final document", err)
		}
		if _, err := store.DeleteRoom(b.Context(), room.ID); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

// BenchmarkConcurrentExport measures one accepted write overlapping one export
// request. Both operations start from a common barrier; only their combined
// wall time is timed by B.Loop. Each iteration starts with an empty room.
func BenchmarkConcurrentExport(b *testing.B) {
	for _, mode := range []string{"hot", "independent"} {
		b.Run("postgres/"+mode, func(b *testing.B) {
			benchmarkConcurrentExport(b, mode)
		})
	}
}

func benchmarkConcurrentExport(b *testing.B, mode string) {
	b.Helper()
	store := NewRooms("postgres", zap.NewNop(), openRoomContractDB(b, "postgres"))
	verifyBenchmarkDriver(b, store)
	svc := collaboration.NewService(store)
	var readTime, writeTime time.Duration
	var waits time.Duration
	total := 0
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		total++
		input := roomInput(fmt.Sprintf("concurrent-export-%d", total))
		room, err := store.Create(b.Context(), input)
		if err != nil {
			b.Fatal(err)
		}
		writer := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
		_, client, err := store.Bootstrap(b.Context(), writer.Alias, writer.Token)
		if err != nil {
			b.Fatal(err)
		}
		reader := writer
		readRoom := room
		if mode == "independent" {
			other := roomInput(fmt.Sprintf("concurrent-reader-%d", total))
			readRoom, err = store.Create(b.Context(), other)
			if err != nil {
				b.Fatal(err)
			}
			reader = collaboration.Actor{Alias: other.Alias, Token: other.SessionDigest}
		}
		req := editRequest(client, `[[0,"x"]]`)
		start := make(chan struct{})
		type result struct {
			receipt collaboration.Receipt
			err     error
			elapsed time.Duration
		}
		accepted := make(chan result, 1)
		type exported struct {
			cut     export.Cut
			err     error
			elapsed time.Duration
		}
		exportedCut := make(chan exported, 1)
		before := store.db.Stats()
		go func() {
			<-start
			at := time.Now()
			receipt, err := svc.PushBatch(b.Context(), writer, req)
			accepted <- result{receipt, err, time.Since(at)}
		}()
		go func() {
			<-start
			at := time.Now()
			cut, err := store.ReadExport(b.Context(), reader)
			exportedCut <- exported{cut, err, time.Since(at)}
		}()
		b.StartTimer()
		close(start)
		committed, read := <-accepted, <-exportedCut
		b.StopTimer()
		waits += store.db.Stats().WaitDuration - before.WaitDuration
		readTime += read.elapsed
		writeTime += committed.elapsed
		if committed.err != nil || committed.receipt.LastRevision != 1 || read.err != nil {
			b.Fatal("concurrent operation failed", committed.err, read.err)
		}
		verifyConcurrentExport(b, read.cut, mode)
		head, err := svc.Document(b.Context(), writer)
		if err != nil || head.Revision != 1 || head.Text != "x" {
			b.Fatal("write lost", err)
		}
		if _, err := store.DeleteRoom(b.Context(), room.ID); err != nil {
			b.Fatal(err)
		}
		if mode == "independent" {
			if _, err := store.DeleteRoom(b.Context(), readRoom.ID); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(readTime.Nanoseconds())/float64(total), "read-ns/op")
	b.ReportMetric(float64(writeTime.Nanoseconds())/float64(total), "write-ns/op")
	b.ReportMetric(float64(waits.Nanoseconds())/float64(total), "pool-wait-ns/op")
}

func verifyConcurrentExport(b *testing.B, cut export.Cut, mode string) {
	b.Helper()
	final := cut.Final
	if final.Revision < 0 || final.Revision > 1 || mode == "independent" && final.Revision != 0 {
		b.Fatal("invalid concurrent export revision")
	}
	want := ""
	if final.Revision == 1 {
		want = "x"
	}
	if final.Text != want {
		b.Fatal("inconsistent concurrent export text")
	}
	var count int64
	for _, event := range cut.Events {
		count += int64(len(event.Updates))
	}
	if count != final.Revision {
		b.Fatal("inconsistent concurrent export journal")
	}
}
