package transport

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/gin-gonic/gin"
	"modernc.org/sqlite"
	sqlitecode "modernc.org/sqlite/lib"
)

const (
	transportHTTP      = "http"
	transportWS        = "ws"
	transportSSE       = "sse"
	invalidRequestCode = "invalid_request"
	latencyBucketCount = 17
)

func latencyBuckets() [latencyBucketCount]time.Duration {
	return [latencyBucketCount]time.Duration{
		time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond,
		50 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond,
		time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second,
		time.Minute, 5 * time.Minute, time.Hour, 24 * time.Hour,
	}
}

type durationHistogram struct {
	mu      sync.Mutex
	buckets [latencyBucketCount]uint64
	count   uint64
	seconds float64
}

func (h *durationHistogram) add(duration time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, upper := range latencyBuckets() {
		if duration <= upper {
			h.buckets[i]++
			break
		}
	}
	h.count++
	h.seconds += duration.Seconds()
}

func (h *durationHistogram) observe(start time.Time) { h.add(time.Since(start)) }

func (h *durationHistogram) write(out *strings.Builder, name, labels string) {
	h.mu.Lock()
	buckets, count, seconds := h.buckets, h.count, h.seconds
	h.mu.Unlock()
	prefix := labels
	if prefix != "" {
		prefix += ","
		labels = "{" + labels + "}"
	}
	var cumulative uint64
	for i, upper := range latencyBuckets() {
		cumulative += buckets[i]
		fmt.Fprintf(out, "%s_bucket{%sle=%q} %d\n", name, prefix, fmt.Sprint(upper.Seconds()), cumulative)
	}
	fmt.Fprintf(out, "%s_bucket{%sle=\"+Inf\"} %d\n%s_count%s %d\n%s_sum%s %g\n", name, prefix, count, name, labels, count, name, labels, seconds)
}

type streamMetrics struct {
	opened            atomic.Uint64
	bootstrap, replay durationHistogram
}

type serviceMetrics struct {
	extra                            *monitoringMetrics
	history                          *metricsHistory
	catalog                          *metricCatalog
	settings                         interface{ WriteMetrics(*strings.Builder) }
	hub                              *realtime.Hub
	dbStats                          func() sql.DBStats
	driver                           string
	batches                          map[string]*atomic.Uint64
	httpBatch, wsBatch               durationHistogram
	ws, sse                          streamMetrics
	httpReplay, export               durationHistogram
	replayedSSE, busy                atomic.Uint64
	clientEcho, clientPending        durationHistogram
	clientFallback, clientStaleRetry atomic.Uint64
}

func newServiceMetrics(hub *realtime.Hub, stats func() sql.DBStats, driver string) *serviceMetrics {
	batchReasons := [...]string{
		"invalid_origin", "csrf_required", "invalid_changeset", invalidRequestCode, "stale_revision",
		"idempotency_conflict", "state_conflict", "sync_before_join", "batch_too_large", "document_too_large",
		"public_creation_disabled", "rate_limited", "invalid_alias", "alias_taken", "revision_not_found",
		"room_not_found", "session_required", "invalid_reviewer_secret", "reviewer_required", "room_closed",
		"client_forbidden", "storage_unavailable", "internal_error",
	}
	m := &serviceMetrics{hub: hub, dbStats: stats, driver: driver, batches: make(map[string]*atomic.Uint64), catalog: newMetricCatalog()}
	for _, transport := range []string{transportHTTP, transportWS} {
		for _, outcome := range []string{"committed", "duplicate"} {
			m.batches[batchLabels(transport, outcome, "")] = &atomic.Uint64{}
		}
		for _, reason := range batchReasons {
			m.batches[batchLabels(transport, "rejected", reason)] = &atomic.Uint64{}
		}
	}
	return m
}

func batchLabels(transport, outcome, reason string) string {
	return fmt.Sprintf("transport=%q,outcome=%q,reason=%q", transport, outcome, reason)
}

func (m *serviceMetrics) rejectBatch(transport, reason string) {
	if m == nil {
		return
	}
	count := m.batches[batchLabels(transport, "rejected", reason)]
	if count == nil {
		count = m.batches[batchLabels(transport, "rejected", "internal_error")]
	}
	count.Add(1)
}

func (m *serviceMetrics) batch(transport string, since time.Time, result collaboration.BatchResult, err error) {
	if m == nil {
		return
	}
	histogram := &m.httpBatch
	if transport == transportWS {
		histogram = &m.wsBatch
	}
	histogram.observe(since)
	if err != nil {
		_, reason, _ := roomOutcome(err)
		m.rejectBatch(transport, reason)
		if storageErr, ok := errors.AsType[*sqlite.Error](err); ok {
			switch storageErr.Code() & 0xff {
			case sqlitecode.SQLITE_BUSY, sqlitecode.SQLITE_LOCKED:
				m.busy.Add(1)
			}
		}
		return
	}
	outcome := "committed"
	if result.Duplicate {
		outcome = "duplicate"
	}
	m.batches[batchLabels(transport, outcome, "")].Add(1)
}

func (m *serviceMetrics) stream(transport string, replayed bool, started time.Time) *streamMetrics {
	if m == nil {
		return nil
	}
	stream := &m.ws
	if transport == transportSSE {
		stream = &m.sse
		if replayed {
			m.replayedSSE.Add(1)
		}
	}
	stream.opened.Add(1)
	stream.bootstrap.observe(started)
	return stream
}

func (m *serviceMetrics) exposition() string {
	var out strings.Builder
	if m.settings != nil {
		m.settings.WriteMetrics(&out)
	}
	rooms, connections := m.hub.Counts()
	writeScalar(&out, "potampad_connected_rooms", "gauge", "", rooms)
	writeScalar(&out, "potampad_connections", "gauge", "", connections)
	fmt.Fprintf(&out, "# TYPE potampad_streams_total counter\npotampad_streams_total{transport=\"ws\"} %d\npotampad_streams_total{transport=\"sse\"} %d\n", m.ws.opened.Load(), m.sse.opened.Load())
	writeScalar(&out, "potampad_sse_replay_total", "counter", "", m.replayedSSE.Load())
	writeScalar(&out, "potampad_sqlite_busy_total", "counter", "", m.busy.Load())
	out.WriteString("# TYPE potampad_batches_total counter\n")
	for labels, count := range m.batches {
		fmt.Fprintf(&out, "potampad_batches_total{%s} %d\n", labels, count.Load())
	}
	writeHistogram(&out, "potampad_batch_duration_seconds", map[string]*durationHistogram{transportHTTP: &m.httpBatch, transportWS: &m.wsBatch})
	writeHistogram(&out, "potampad_stream_bootstrap_duration_seconds", map[string]*durationHistogram{transportWS: &m.ws.bootstrap, transportSSE: &m.sse.bootstrap})
	writeHistogram(&out, "potampad_replay_duration_seconds", map[string]*durationHistogram{transportHTTP: &m.httpReplay, transportWS: &m.ws.replay, transportSSE: &m.sse.replay})
	writeHistogram(&out, "potampad_export_duration_seconds", map[string]*durationHistogram{"": &m.export})
	writeHistogram(&out, "potampad_client_echo_duration_seconds", map[string]*durationHistogram{"": &m.clientEcho})
	writeHistogram(&out, "potampad_client_pending_age_seconds", map[string]*durationHistogram{"": &m.clientPending})
	writeScalar(&out, "potampad_client_sse_fallback_total", "counter", "", m.clientFallback.Load())
	writeScalar(&out, "potampad_client_stale_retry_total", "counter", "", m.clientStaleRetry.Load())
	if m.dbStats != nil {
		stats := m.dbStats()
		labels := fmt.Sprintf("{driver=%q}", m.driver)
		writeScalar(&out, "potampad_db_pool_in_use", "gauge", labels, stats.InUse)
		writeScalar(&out, "potampad_db_pool_max", "gauge", labels, stats.MaxOpenConnections)
		writeScalar(&out, "potampad_db_pool_wait_total", "counter", labels, stats.WaitCount)
		writeScalar(&out, "potampad_db_pool_wait_seconds_total", "counter", labels, stats.WaitDuration.Seconds())
	}
	if m.extra != nil {
		m.extra.write(&out)
	}
	return out.String()
}

func (m *serviceMetrics) serve(c *gin.Context) {
	c.Header("Cache-Control", noStore)
	c.Data(http.StatusOK, "text/plain; version=0.0.4; charset=utf-8", []byte(m.exposition()))
}

func writeScalar(out *strings.Builder, name, kind, labels string, value any) {
	fmt.Fprintf(out, "# TYPE %s %s\n%s%s %v\n", name, kind, name, labels, value)
}

func writeHistogram(out *strings.Builder, name string, series map[string]*durationHistogram) {
	fmt.Fprintf(out, "# TYPE %s histogram\n", name)
	for transport, histogram := range series {
		labels := ""
		if transport != "" {
			labels = fmt.Sprintf("transport=%q", transport)
		}
		histogram.write(out, name, labels)
	}
}
