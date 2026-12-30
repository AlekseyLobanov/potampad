package health

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap/zapcore"

	"github.com/AlekseyLobanov/potampad/logging"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type testProbe func(context.Context) StorageResult

func (p testProbe) Diagnose(ctx context.Context) StorageResult { return p(ctx) }
func goodStorage() StorageResult {
	return StorageResult{Check{Status: "ok"}, Check{Status: "ok"}, Check{Status: "skipped", Reason: "unsupported"}}
}

func TestLifecycleAndObservations(t *testing.T) {
	var loaded atomic.Bool
	s := New(testProbe(func(context.Context) StorageResult { return goodStorage() }), loaded.Load, zap.NewNop())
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
	loaded.Store(true)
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
	core, logs := observer.New(zap.DebugLevel)
	s := New(testProbe(func(ctx context.Context) StorageResult {
		if count.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return goodStorage()
	}), func() bool { return true }, zap.New(core))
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
	s.observeReadiness()
	awaitLogWriter(t, s)
	if entries := logs.FilterMessage("application readiness changed").All(); len(entries) != 1 || entries[0].ContextMap()["ready"] != true {
		t.Fatal(entries)
	}
}

func TestDrainDuringProbe(t *testing.T) {
	started := make(chan struct{})
	s := New(testProbe(func(ctx context.Context) StorageResult { close(started); <-ctx.Done(); return goodStorage() }), func() bool { return true }, zap.NewNop())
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
	}), func() bool { return true }, zap.NewNop())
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

func TestPassiveAvailabilityCannotBlockDrain(t *testing.T) {
	var staging atomic.Bool
	s := New(testProbe(func(context.Context) StorageResult { return goodStorage() }), func() bool { return true }, zap.NewNop())
	s.Passive("optional", true, &staging, "staging_unavailable")
	s.MarkRunning()
	if got := s.Readiness(t.Context()); !got.Ready || len(got.Checks) != 5 {
		t.Fatal(got)
	}
	if got := s.Snapshot(t.Context()); !got.Ready || got.Status != "degraded" {
		t.Fatal(got)
	}
	staging.Store(true)
	if got := s.Snapshot(t.Context()); got.Status != "ok" {
		t.Fatal(got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { s.BeginDrain(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("drain blocked")
	}
	if got := s.Readiness(t.Context()); got.Ready || got.Checks["lifecycle"].Reason != "draining" {
		t.Fatal(got)
	}
}

func TestApplicationReadinessReasonTransitions(t *testing.T) {
	core, events := observer.New(zap.DebugLevel)
	var current atomic.Pointer[StorageResult]
	good := goodStorage()
	current.Store(&good)
	s := New(testProbe(func(context.Context) StorageResult { return *current.Load() }), func() bool { return true }, zap.New(core))
	s.MarkRunning()
	measure := func(result StorageResult) {
		t.Helper()
		current.Store(&result)
		s.mu.Lock()
		s.completed = time.Time{}
		s.mu.Unlock()
		s.Readiness(t.Context())
		s.observeReadiness()
	}
	measure(good)
	readonly := good
	readonly.Writable = Check{Status: "failed", Reason: "database_read_only"}
	measure(readonly)
	measure(readonly)
	broken := readonly
	broken.Writable = Check{Status: "failed", Reason: "write_check_failed"}
	measure(broken)
	measure(good)
	s.BeginDrain()
	awaitLogWriter(t, s)
	logs := events.FilterMessage("application readiness changed").All()
	if len(logs) != 5 {
		t.Fatalf("transitions: %v", logs)
	}
	for i, want := range []string{"", "database_read_only", "write_check_failed", "", "draining"} {
		fields := logs[i].ContextMap()
		reasons, ok := fields["reasons"].([]any)
		if !ok {
			t.Fatal(fields)
		}
		if want == "" {
			if len(reasons) != 0 || fields["ready"] != true {
				t.Fatal(fields)
			}
		} else if len(reasons) != 1 || reasons[0] != want || fields["ready"] != false {
			t.Fatal(fields)
		}
	}
}

func awaitLogWriter(t *testing.T, s *Service) {
	t.Helper()
	until := time.Now().Add(time.Second)
	for {
		if s.transitions.Pending() == 0 {
			return
		}
		if time.Now().After(until) {
			t.Fatal("log writer did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

type blockedLogSink struct {
	entered chan struct{}
	release chan struct{}
	count   atomic.Int32
	output  strings.Builder
}

func (s *blockedLogSink) Write(p []byte) (int, error) {
	if s.count.Add(1) == 1 {
		close(s.entered)
		<-s.release
	}
	s.output.WriteString(string(p))
	return len(p), nil
}
func (*blockedLogSink) Sync() error { return nil }

func TestBlockedLogSinkDoesNotBlockDrain(t *testing.T) {
	sink := &blockedLogSink{entered: make(chan struct{}), release: make(chan struct{})}
	logger := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), sink, zap.DebugLevel))
	var result atomic.Pointer[StorageResult]
	good := goodStorage()
	bad := good
	bad.Writable = Check{Status: failed, Reason: "database_read_only"}
	result.Store(&good)
	s := New(testProbe(func(context.Context) StorageResult { return *result.Load() }), func() bool { return true }, logger)
	s.MarkRunning()
	if !s.Readiness(t.Context()).Ready {
		t.Fatal("ready")
	}
	<-sink.entered
	defer func() {
		close(sink.release)
		awaitLogWriter(t, s)
		lines := strings.Split(strings.TrimSpace(sink.output.String()), "\n")
		last := lines[len(lines)-1]
		if !strings.Contains(last, `"reasons":["draining"]`) {
			t.Error("missing final drain transition", last)
		}
	}()
	for i := range logging.MaxPendingTransitions + 5 {
		if i%2 == 0 {
			result.Store(&bad)
		} else {
			result.Store(&good)
		}
		s.mu.Lock()
		s.completed = time.Time{}
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		_ = s.Readiness(ctx)
		cancel()
		s.observeReadiness()
	}
	queued := s.transitions.Pending()
	if queued > logging.MaxPendingTransitions+1 || sink.count.Load() != 1 {
		t.Fatal("unbounded transition writer", queued)
	}
	done := make(chan struct{})
	go func() { s.BeginDrain(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("drain blocked on logging")
	}
	if s.Readiness(t.Context()).Ready {
		t.Fatal("draining ready")
	}
}
