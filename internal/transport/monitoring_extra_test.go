package transport

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

func TestMonitoringHTTP(t *testing.T) {
	m := newMonitoringMetrics(config.Config{}, nil, nil, nil)
	router := gin.New()
	router.Use(m.middleware, recoverRequests(zap.NewNop()))
	router.POST("/api/v1/rooms/:alias/updates", func(c *gin.Context) {
		if _, err := io.ReadAll(c.Request.Body); err != nil {
			t.Error(err)
		}
		c.String(http.StatusAccepted, "done")
	})
	router.GET("/api/v1/manage/rooms/:id", func(*gin.Context) { panic("test") })
	response := browserCall(router, http.MethodPost, "/api/v1/rooms/private-alias/updates", "hello", nil)
	if response.Code != http.StatusAccepted {
		t.Fatal(response.Code)
	}
	if response := browserCall(router, http.MethodGet, "/api/v1/manage/rooms/private-id", "", nil); response.Code != http.StatusInternalServerError {
		t.Fatal(response.Code)
	}
	var out strings.Builder
	m.write(&out)
	for _, want := range []string{
		`potampad_http_requests_total{group="sync",status="2xx"} 1`,
		`potampad_http_request_duration_seconds_count{group="sync"} 1`,
		`potampad_http_requests_total{group="management",status="5xx"} 1`,
		`potampad_http_requests_in_flight{group="sync"} 0`,
		`potampad_transport_received_bytes_total{transport="http"} 5`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
	if got := m.traffic[networkHTTP].sent.Load(); got < 4 {
		t.Fatalf("HTTP response bytes: %d", got)
	}
	if strings.Contains(out.String(), "private-alias") || strings.Contains(out.String(), "private-id") {
		t.Fatal("request identity leaked in metrics")
	}
}

func TestMonitoringGroups(t *testing.T) {
	for _, tc := range []struct {
		path, route string
		want        int
	}{
		{"/scrape", "/scrape", groupMonitoring},
		{"/api/v1/admin/metrics/history", "/api/v1/admin/metrics/history", groupMonitoring},
		{"/healthz", "/healthz", groupHealth},
		{"/readyz", "/readyz", groupHealth},
		{"/api/v1/admin/rooms", "/api/v1/admin/rooms", groupAdmin},
		{"/api/v1/manage/rooms", "/api/v1/manage/rooms", groupManagement},
		{"/api/v1/rooms/r/history/feed", "/api/v1/rooms/:alias/history/feed", groupHistory},
		{"/api/v1/rooms/r/events", "/api/v1/rooms/:alias/events", groupSync},
		{"/api/v1/other", "", groupAPI},
		{"/index.html", "", groupStatic},
	} {
		if got := requestGroup(tc.path, tc.route, "/scrape"); got != tc.want {
			t.Errorf("%q: %d, want %d", tc.path, got, tc.want)
		}
	}
}

func TestMonitoringDatabaseCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.sqlite")
	if err := os.WriteFile(path, []byte("database"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Database: config.Database{Driver: "sqlite", SQLitePath: path}}
	ready := false
	m := newMonitoringMetrics(cfg, func(context.Context) error {
		if !ready {
			return errors.New("test readiness unavailable")
		}
		return nil
	}, presence.NewService(), nil)
	m.measureReadiness(t.Context())
	m.measureDatabaseSize(t.Context())
	if got := m.database; got.ready != 0 || got.bytes != 8 || got.walBytes != 0 || math.IsNaN(got.measuredAt) {
		t.Fatalf("initial: %+v", got)
	}
	if err := os.WriteFile(path+"-wal", []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	ready = true
	m.measureReadiness(t.Context())
	m.measureDatabaseSize(t.Context())
	if got := m.database; got.ready != 1 || got.walBytes != 3 {
		t.Fatalf("updated: %+v", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	m.measureDatabaseSize(t.Context())
	if got := m.database; got.bytes != 8 || got.walBytes != 3 {
		t.Fatalf("last success lost: %+v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m.start(ctx)
	var out strings.Builder
	m.write(&out)
	for _, want := range []string{"potampad_database_ready 1", `potampad_database_size_bytes{driver="sqlite"} 8`, `potampad_database_wal_bytes{driver="sqlite"} 3`, "potampad_process_uptime_seconds", "potampad_go_heap_bytes", "potampad_go_gc_pause_seconds_total"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestMonitoringStorageOutcome(t *testing.T) {
	m := newMonitoringMetrics(config.Config{}, nil, nil, nil)
	m.observeStorage("write", time.Millisecond, nil)
	m.observeStorage("write", time.Millisecond, storage.ErrRoomNotFound)
	m.observeStorage("write", time.Millisecond, errors.New("backend failure"))
	m.observeStorage("unknown", time.Millisecond, nil)
	var out strings.Builder
	m.writeStorage(&out)
	for _, want := range []string{
		`potampad_storage_operations_total{operation="write",outcome="success"} 1`,
		`potampad_storage_operations_total{operation="write",outcome="rejected"} 1`,
		`potampad_storage_operations_total{operation="write",outcome="error"} 1`,
		`potampad_storage_operation_duration_seconds_count{operation="write"} 3`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestMonitoringStreamAccounting(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Metrics.Enabled = true
	router := roomRouterForDatabase(t, cfg, db, true)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	editor := editorClient(t, router, owner)
	server := httptest.NewServer(router)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + editRoom + "/ws?after_event_seq=1&client_id=" + editor
	headers := http.Header{"Origin": []string{testOrigin}, "Cookie": []string{owner.Name + "=" + owner.Value}}
	socket, response, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if response != nil && response.Body != nil {
		defer func() { _ = response.Body.Close() }()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = socket.CloseNow() }()
	first := `{"protocol_version":1,"base_revision":0,"batch_id":"` + retryBatchID + `","client_id":"` + editor + `","updates":[{"changes":[[0,"one"]]}]}`
	if err := socket.Write(ctx, websocket.MessageText, []byte(`{"type":"edit.push","request_id":"request-0","payload":`+first+`}`)); err != nil {
		t.Fatal(err)
	}
	checkSocketCommit(ctx, t, socket)
	checkStreamScrape(t, router, cfg.Metrics.Endpoint(), []string{`potampad_active_streams{transport="ws"} 1`, `potampad_http_requests_total{group="sync",status="1xx"} 1`, `potampad_stream_messages_received_total{transport="ws"} 1`, `potampad_http_request_duration_seconds_count{group="sync"} 0`, `potampad_http_requests_in_flight{group="sync"} 0`})
	if err := socket.CloseNow(); err != nil {
		t.Fatal(err)
	}
	fallback := openEventStream(t, server.URL, editor, "1", "2", owner)
	defer func() { _ = fallback.Body.Close() }()
	readEventID(t, fallback, "2")
	checkStreamScrape(t, router, cfg.Metrics.Endpoint(), []string{`potampad_active_streams{transport="sse"} 1`, `potampad_http_requests_total{group="sync",status="2xx"} 1`, `potampad_http_request_duration_seconds_count{group="sync"} 0`, `potampad_http_requests_in_flight{group="sync"} 0`})
}

func checkStreamScrape(t *testing.T, router http.Handler, endpoint string, samples []string) {
	t.Helper()
	body := browserCall(router, http.MethodGet, endpoint, "", nil).Body.String()
	for _, sample := range samples {
		if !strings.Contains(body, sample) {
			t.Errorf("missing metric %s", sample)
		}
	}
}

func TestMonitoringSSEDoesNotDoubleCount(t *testing.T) {
	m := newMonitoringMetrics(config.Config{}, nil, nil, nil)
	service := &serviceMetrics{extra: m}
	router := gin.New()
	router.Use(m.middleware)
	router.GET("/api/v1/rooms/:alias/events", func(c *gin.Context) {
		stream := newEventStream(c.Writer, zap.NewNop())
		stream.traffic = service.openTraffic(c, networkSSE, http.StatusOK)
		defer stream.traffic.close()
		if !stream.write("bootstrap", ": connected\n\n") {
			t.Error("bootstrap failed")
		}
	})
	response := browserCall(router, http.MethodGet, "/api/v1/rooms/example/events", "", nil)
	if response.Code != http.StatusOK || response.Body.String() != ": connected\n\n" {
		t.Fatalf("response %d %q", response.Code, response.Body.String())
	}
	if got := m.traffic[networkHTTP].sent.Load(); got != 0 {
		t.Fatalf("SSE bytes counted in HTTP: %d", got)
	}
	if got := m.traffic[networkSSE].sent.Load(); got != uint64(max(response.Body.Len(), 0)) {
		t.Fatalf("SSE sent: %d", got)
	}
	if got := m.traffic[networkSSE].active.Load(); got != 0 {
		t.Fatalf("SSE remains active: %d", got)
	}
}

func TestMonitoringWorkerStops(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	called := make(chan struct{}, 1)
	m := newMonitoringMetrics(config.Config{}, func(context.Context) error {
		called <- struct{}{}
		return nil
	}, nil, nil)
	done := make(chan struct{})
	go func() { m.start(ctx); close(done) }()
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("readiness was not sampled")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("metrics worker did not stop")
	}
}
