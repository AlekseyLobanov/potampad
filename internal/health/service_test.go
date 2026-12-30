package health

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type testProbe func(context.Context) StorageResult

func (p testProbe) Diagnose(ctx context.Context) StorageResult { return p(ctx) }
func goodStorage() StorageResult {
	return StorageResult{Check{Status: "ok"}, Check{Status: "ok"}, Check{Status: "skipped", Reason: "unsupported"}}
}

func TestLifecycleAndObservations(t *testing.T) {
	loaded := false
	s := New(testProbe(func(context.Context) StorageResult { return goodStorage() }), func() bool { return loaded })
	defer s.BeginDrain()
	s.Register("archive", time.Hour, false)
	s.Register("history", time.Hour, true)
	if s.Snapshot(t.Context()).Ready {
		t.Fatal("starting ready")
	}
	s.MarkRunning()
	if s.Snapshot(t.Context()).Ready {
		t.Fatal("missing snapshot ready")
	}
	loaded = true
	snap := s.Snapshot(t.Context())
	if !snap.Ready || snap.Status != "ok" || snap.Checks["archive"].Status != "disabled" || snap.Checks["history"].Status != "unknown" {
		t.Fatal(snap)
	}
	for range 2 {
		s.Observe(t.Context(), "history", errors.New("synthetic"))
	}
	snap = s.Snapshot(t.Context())
	if !snap.Ready || snap.Status != "degraded" || snap.Checks["history"].ConsecutiveFailures != 2 {
		t.Fatal(snap)
	}
	s.Observe(t.Context(), "history", nil)
	if s.Snapshot(t.Context()).Status != "ok" {
		t.Fatal("no recovery")
	}
	s.mu.Lock()
	entry := s.observations["history"]
	old := time.Now().Add(-2 * time.Hour)
	entry.check.CheckedAt = &old
	s.observations["history"] = entry
	s.mu.Unlock()
	if s.Snapshot(t.Context()).Checks["history"].Reason != "stale" {
		t.Fatal("not stale")
	}
	s.BeginDrain()
	if s.Snapshot(t.Context()).Ready {
		t.Fatal("draining ready")
	}
}

func TestSharedProbe(t *testing.T) {
	var count atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	s := New(testProbe(func(ctx context.Context) StorageResult {
		if count.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return goodStorage()
	}), func() bool { return true })
	defer s.BeginDrain()
	s.MarkRunning()
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan Snapshot, 1)
	go func() { first <- s.Snapshot(ctx) }()
	<-started
	results := make(chan Snapshot, 100)
	for range 100 {
		go func() { results <- s.Snapshot(t.Context()) }()
	}
	cancel()
	if (<-first).Ready {
		t.Fatal("canceled caller ready")
	}
	close(release)
	for range 100 {
		if !(<-results).Ready {
			t.Fatal("shared probe failed")
		}
	}
	if count.Load() != 1 {
		t.Fatal(count.Load())
	}
	s.mu.Lock()
	s.completed = time.Now().Add(-2 * time.Second)
	s.mu.Unlock()
	if !s.Snapshot(t.Context()).Ready || count.Load() != 2 {
		t.Fatal("TTL not honored")
	}
}

func TestDrainDuringProbe(t *testing.T) {
	started := make(chan struct{})
	s := New(testProbe(func(ctx context.Context) StorageResult { close(started); <-ctx.Done(); return goodStorage() }), func() bool { return true })
	s.MarkRunning()
	result := make(chan Snapshot, 1)
	go func() { result <- s.Snapshot(t.Context()) }()
	<-started
	s.BeginDrain()
	if (<-result).Ready || s.Snapshot(t.Context()).Ready {
		t.Fatal("draining ready")
	}
}

func TestCachedMetricProjectionAndSnapshotOwnership(t *testing.T) {
	duration := int64(3)
	checked := time.Now()
	s := New(testProbe(func(context.Context) StorageResult {
		result := goodStorage()
		result.Database.DurationMS = &duration
		result.Database.CheckedAt = &checked
		return result
	}), func() bool { return true })
	defer s.BeginDrain()
	s.Register("history", time.Second, true)
	s.mu.Lock()
	entry := s.observations["history"]
	entry.since = time.Now().Add(-time.Hour)
	s.observations["history"] = entry
	s.mu.Unlock()
	s.MarkRunning()
	snap := s.Snapshot(t.Context())
	if snap.Checks["history"].Status != "unknown" {
		t.Fatal(snap)
	}
	*snap.Checks["database"].DurationMS = 99
	if got := *s.Snapshot(t.Context()).Checks["database"].DurationMS; got != 3 {
		t.Fatal(got)
	}
	if db, ready := s.CurrentReadiness(); !db || !ready {
		t.Fatal(db, ready)
	}
	s.BeginDrain()
	if db, ready := s.CurrentReadiness(); !db || ready {
		t.Fatal(db, ready)
	}
}
