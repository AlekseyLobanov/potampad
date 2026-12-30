package transport

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/health"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
)

const (
	groupAPI = iota
	groupAdmin
	groupManagement
	groupSync
	groupHistory
	groupHealth
	groupMonitoring
	groupStatic
	groupCount
)

const (
	networkHTTP = iota
	networkWS
	networkSSE
	networkCount
)

const (
	statusClasses      = 5
	statusClassDivisor = 100
	metricCounter      = "counter"
	observedRequest    = "metrics_request"
	readinessInterval  = 30 * time.Second
	storageInterval    = 5 * time.Minute
	probeTimeout       = time.Second
)

func groupNames() [groupCount]string {
	return [groupCount]string{"api", "admin", "management", "sync", "history", "health", "monitoring", "static"}
}

func networkNames() [networkCount]string {
	return [networkCount]string{transportHTTP, transportWS, transportSSE}
}

const (
	storageWrite = iota
	storageRead
	storageBootstrap
	storageHistory
	storageExport
	storageCreate
	storageJoin
	storageCount
)

func storageNames() [storageCount]string {
	return [storageCount]string{"write", "read", "bootstrap", "history", "export", "create", "join"}
}

const (
	outcomeSuccess = iota
	outcomeRejected
	outcomeError
	outcomeCount
)

func outcomeNames() [outcomeCount]string {
	return [outcomeCount]string{"success", "rejected", "error"}
}

type httpObservations struct {
	count    [statusClasses]atomic.Uint64
	inFlight atomic.Int64
	latency  durationHistogram
}

type trafficObservations struct {
	received, sent                 atomic.Uint64
	receivedMessages, sentMessages atomic.Uint64
	active                         atomic.Int64
	failures                       atomic.Uint64
}

func (t *trafficObservations) receive(size int) {
	if t != nil {
		t.received.Add(uint64(max(0, size)))
		t.receivedMessages.Add(1)
	}
}

func (t *trafficObservations) send(size int) {
	if t != nil {
		t.sent.Add(uint64(max(0, size)))
		t.sentMessages.Add(1)
	}
}

func (t *trafficObservations) failure(err error) {
	if t != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, net.ErrClosed) &&
		!errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
		t.failures.Add(1)
	}
}

func (t *trafficObservations) close() {
	if t != nil {
		t.active.Add(-1)
	}
}

type storageObservations struct {
	counts  [outcomeCount]atomic.Uint64
	latency durationHistogram
}

type databaseMeasurements struct {
	ready, bytes, walBytes, measuredAt float64
}

type monitoringMetrics struct {
	diagnostic   *health.Service
	overallReady float64
	store        *storage.Rooms
	cfg          config.Database
	endpoint     string
	ready        func(context.Context) error
	live         *presence.Service
	db           *sql.DB
	startedAt    time.Time

	http    [groupCount]httpObservations
	traffic [networkCount]trafficObservations
	storage [storageCount]storageObservations

	databaseMu sync.Mutex
	database   databaseMeasurements
}

func newMonitoringMetrics(cfg config.Config, ready func(context.Context) error, live *presence.Service, db *sql.DB) *monitoringMetrics {
	return &monitoringMetrics{
		cfg: cfg.Database, endpoint: cfg.Metrics.Endpoint(), ready: ready, live: live, db: db, startedAt: time.Now(),
		database: databaseMeasurements{ready: math.NaN(), bytes: math.NaN(), walBytes: math.NaN(), measuredAt: math.NaN()},
	}
}

func (m *monitoringMetrics) bindStore(store *storage.Rooms) {
	if m != nil && store != nil {
		m.store = store
		store.SetMetricsObserver(m.observeStorage)
	}
}

func (m *monitoringMetrics) observeStorage(operation string, duration time.Duration, err error) {
	for i, name := range storageNames() {
		if name != operation {
			continue
		}
		outcome := outcomeSuccess
		if err != nil {
			status, _, _ := roomOutcome(err)
			outcome = outcomeError
			if status < http.StatusInternalServerError || errors.Is(err, context.Canceled) || errors.Is(err, access.ErrAPIRequired) {
				outcome = outcomeRejected
			}
		}
		m.storage[i].counts[outcome].Add(1)
		m.storage[i].latency.add(duration)
		return
	}
}

func requestGroup(path, route, endpoint string) int {
	switch {
	case path == endpoint, strings.HasPrefix(route, "/api/v1/admin/metrics"):
		return groupMonitoring
	case path == "/healthz", path == "/readyz":
		return groupHealth
	case strings.HasPrefix(route, "/api/v1/admin/"):
		return groupAdmin
	case strings.HasPrefix(route, managementPath+"/"):
		return groupManagement
	case strings.Contains(route, "/history/"):
		return groupHistory
	case strings.HasSuffix(route, "/updates"), strings.HasSuffix(route, "/events"), strings.HasSuffix(route, "/ws"), strings.HasSuffix(route, "/sync"), strings.Contains(route, "/presence"):
		return groupSync
	case strings.HasPrefix(path, "/api/"):
		return groupAPI
	default:
		return groupStatic
	}
}

type metricsBody struct {
	io.ReadCloser
	bytes uint64
}

func (b *metricsBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.bytes += uint64(max(n, 0))
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}
	if err != nil {
		return n, fmt.Errorf("read measured body: %w", err)
	}
	return n, nil
}

type requestObservation struct {
	metrics  *httpObservations
	started  time.Time
	streamed bool
}

func (o *requestObservation) finish(status int, ordinary bool) {
	class := status / statusClassDivisor
	if class >= 1 && class <= statusClasses {
		o.metrics.count[class-1].Add(1)
	}
	if ordinary {
		o.metrics.latency.observe(o.started)
	}
	o.metrics.inFlight.Add(-1)
}

func (m *monitoringMetrics) middleware(c *gin.Context) {
	group := requestGroup(c.Request.URL.Path, c.FullPath(), m.endpoint)
	current := requestObservation{metrics: &m.http[group], started: time.Now()}
	current.metrics.inFlight.Add(1)
	// Only stream routes need to notify middleware explicitly at handshake time.
	if route := c.FullPath(); strings.HasSuffix(route, "/ws") || strings.HasSuffix(route, "/events") {
		c.Set(observedRequest, &current)
	}
	var body *metricsBody
	if c.Request.Body != nil && c.Request.Body != http.NoBody {
		body = &metricsBody{ReadCloser: c.Request.Body}
		c.Request.Body = body
	}
	defer func() {
		if body != nil {
			m.traffic[networkHTTP].received.Add(body.bytes)
		}
		if !current.streamed {
			current.finish(c.Writer.Status(), true)
			m.traffic[networkHTTP].sent.Add(uint64(max(0, c.Writer.Size())))
		}
	}()
	c.Next()
}

// openTraffic records a successfully opened stream at its handshake, excluding
// its lifetime and payload from ordinary HTTP request timing and TX bytes.
func (m *serviceMetrics) openTraffic(c *gin.Context, index, status int) *trafficObservations {
	if m == nil || m.extra == nil {
		return nil
	}
	if value, found := c.Get(observedRequest); found {
		if current, ok := value.(*requestObservation); ok && !current.streamed {
			current.streamed = true
			current.finish(status, false)
		}
	}
	traffic := &m.extra.traffic[index]
	traffic.active.Add(1)
	return traffic
}

func (m *monitoringMetrics) write(out *strings.Builder) {
	if m == nil {
		return
	}
	m.writeSystem(out)
	m.writeDatabase(out)
	if m.live != nil {
		participants, clients := m.live.Counts(time.Now())
		metricScalar(out, "potampad_presence_participants", "gauge", "Live participants deduplicated per room.", "", participants)
		metricScalar(out, "potampad_presence_clients", "gauge", "Live presence clients.", "", clients)
	}
	m.writeHTTP(out)
	m.writeTraffic(out)
	m.writeStorage(out)
	if m.store != nil {
		stats := m.store.AnalyticsCacheStats()
		metricScalar(out, "potampad_analytics_cache_bytes", "gauge", "Accounted analytics cache memory.", "", stats.Bytes)
		metricScalar(out, "potampad_analytics_cache_max_bytes", "gauge", "Configured analytics cache memory limit.", "", stats.Config.MaxMemoryBytes)
		metricScalar(out, "potampad_analytics_cache_enabled", "gauge", "Whether analytics caching is enabled.", "", boolGauge(stats.Config.Enabled))
		metricScalar(out, "potampad_analytics_cache_hits_total", metricCounter, "Analytics cache hits.", "", stats.Hits)
		metricScalar(out, "potampad_analytics_cache_misses_total", metricCounter, "Analytics cache misses.", "", stats.Misses)
		metricScalar(out, "potampad_analytics_cache_evictions_total", metricCounter, "Analytics cache evictions.", "", stats.Evictions)
		metricScalar(out, "potampad_analytics_cache_rejected_total", metricCounter, "Analytics cache rejected entries.", "", stats.Rejected)
		metricScalar(out, "potampad_analytics_cache_builds_total", metricCounter, "Analytics cache computations.", "", stats.Builds)
		metricScalar(out, "potampad_analytics_cache_build_seconds_total", metricCounter, "Analytics cache computation time.", "", float64(stats.BuildNS)/float64(time.Second))
		metricScalar(out, "potampad_group_review_requests_total", metricCounter, "Group overview requests.", "", stats.OverviewRequests)
		metricScalar(out, "potampad_group_review_queries_total", metricCounter, "Group overview SQL statements.", "", stats.OverviewQueries)
		metricScalar(out, "potampad_group_review_rows_read_total", metricCounter, "Group overview SQL rows scanned.", "", stats.OverviewRows)
		metricScalar(out, "potampad_group_review_sql_seconds_total", metricCounter, "Group overview query time including row iteration.", "", float64(stats.OverviewSQLNS)/float64(time.Second))
	}
}

func metricHeader(out *strings.Builder, name, kind, description string) {
	fmt.Fprintf(out, "# HELP %s %s\n# TYPE %s %s\n", name, description, name, kind)
}

func metricScalar(out *strings.Builder, name, kind, description, labels string, value any) {
	fmt.Fprintf(out, "# HELP %s %s\n", name, description)
	writeScalar(out, name, kind, labels, value)
}

func (m *monitoringMetrics) writeHTTP(out *strings.Builder) {
	metricHeader(out, "potampad_http_requests_total", metricCounter, "Completed HTTP requests or accepted stream handshakes by route group and status class.")
	for i, name := range groupNames() {
		for status := range m.http[i].count {
			fmt.Fprintf(out, "potampad_http_requests_total{group=%q,status=\"%dxx\"} %d\n", name, status+1, m.http[i].count[status].Load())
		}
	}
	metricHeader(out, "potampad_http_requests_in_flight", "gauge", "Current HTTP requests excluding established streams.")
	for i, name := range groupNames() {
		fmt.Fprintf(out, "potampad_http_requests_in_flight{group=%q} %d\n", name, m.http[i].inFlight.Load())
	}
	metricHeader(out, "potampad_http_request_duration_seconds", "histogram", "HTTP request duration excluding lifetimes of established streams.")
	for i, name := range groupNames() {
		m.http[i].latency.write(out, "potampad_http_request_duration_seconds", fmt.Sprintf("group=%q", name))
	}
}

func (m *monitoringMetrics) writeTraffic(out *strings.Builder) {
	for _, family := range []struct {
		name, kind, description string
		streamsOnly             bool
		value                   func(*trafficObservations) any
	}{
		{"potampad_transport_received_bytes_total", metricCounter, "Incoming application payload bytes read by transport.", false, func(t *trafficObservations) any { return t.received.Load() }},
		{"potampad_transport_sent_bytes_total", metricCounter, "Outgoing application payload bytes written by transport.", false, func(t *trafficObservations) any { return t.sent.Load() }},
		{"potampad_active_streams", "gauge", "Current accepted stream connections.", true, func(t *trafficObservations) any { return t.active.Load() }},
		{"potampad_stream_errors_total", metricCounter, "Stream IO or encoding errors excluding ordinary disconnects.", true, func(t *trafficObservations) any { return t.failures.Load() }},
		{"potampad_stream_messages_received_total", metricCounter, "Stream application messages received.", true, func(t *trafficObservations) any { return t.receivedMessages.Load() }},
		{"potampad_stream_messages_sent_total", metricCounter, "Stream application messages written including SSE heartbeats.", true, func(t *trafficObservations) any { return t.sentMessages.Load() }},
	} {
		metricHeader(out, family.name, family.kind, family.description)
		for i, name := range networkNames() {
			if family.streamsOnly && i == networkHTTP {
				continue
			}
			fmt.Fprintf(out, "%s{transport=%q} %v\n", family.name, name, family.value(&m.traffic[i]))
		}
	}
}

func (m *monitoringMetrics) writeStorage(out *strings.Builder) {
	metricHeader(out, "potampad_storage_operations_total", metricCounter, "Completed storage operations by bounded operation and outcome.")
	for i, name := range storageNames() {
		for outcome, label := range outcomeNames() {
			fmt.Fprintf(out, "potampad_storage_operations_total{operation=%q,outcome=%q} %d\n", name, label, m.storage[i].counts[outcome].Load())
		}
	}
	metricHeader(out, "potampad_storage_operation_duration_seconds", "histogram", "Storage operation duration including transaction cleanup.")
	for i, name := range storageNames() {
		m.storage[i].latency.write(out, "potampad_storage_operation_duration_seconds", fmt.Sprintf("operation=%q", name))
	}
}

func boolGauge(value bool) int {
	if value {
		return 1
	}
	return 0
}
