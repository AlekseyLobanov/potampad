package transport

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestProxyOrigins(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Metrics.Enabled = true
	router := roomRouterForDatabase(t, cfg, db, true)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	editor := editorClient(t, router, owner)
	req := httptest.NewRequest(http.MethodGet, editRoom+"/ws?after_event_seq=1&client_id="+editor, nil)
	req.Header.Set("Origin", "https://untrusted.example")
	req.Header.Set("X-Forwarded-Host", "untrusted.example")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(owner)
	rejected := httptest.NewRecorder()
	router.ServeHTTP(rejected, req)
	if rejected.Code != http.StatusForbidden {
		t.Fatalf("forwarded origin changed WS origin policy: %d", rejected.Code)
	}
	batch := `{"protocol_version":1,"base_revision":0,"batch_id":"` + retryBatchID + `","client_id":"` + editor + `","updates":[{"changes":[[0,"private draft"]]}]}`
	if response := browserCall(router, http.MethodPost, editRoom+"/updates", batch, owner); response.Code != http.StatusOK {
		t.Fatalf("edit status: %d %s", response.Code, response.Body)
	}
	metrics := browserCall(router, http.MethodGet, "/metrics", "", nil)
	if metrics.Code != http.StatusOK || !strings.Contains(metrics.Body.String(), "potampad_batches_total") {
		t.Fatalf("metrics missing: %d", metrics.Code)
	}
	for _, secret := range []string{owner.Value, editor, retryBatchID, "private draft", "updates-demo", "untrusted.example"} {
		if strings.Contains(metrics.Body.String(), secret) {
			t.Fatal("operational output included private request data")
		}
	}
}

func TestMetricsCollection(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Metrics.Enabled = true
	cfg.Metrics.Path = "/metrics/dadasd"
	core, logs := observer.New(zap.InfoLevel)
	router := roomRouterForDatabase(t, cfg, db, true, zap.New(core))
	if fallback := browserCall(router, http.MethodGet, "/metrics", "", nil); fallback.Code != http.StatusNotFound {
		t.Fatalf("default scrape path remained active: %d", fallback.Code)
	}
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	bootstrap := browserCall(router, http.MethodPost, editRoom+"/clients", "", owner)
	if bootstrap.Code != http.StatusCreated || !strings.Contains(bootstrap.Body.String(), `"sync_metrics_enabled":true`) {
		t.Fatalf("bootstrap did not advertise reporting: %d %s", bootstrap.Code, bootstrap.Body)
	}
	client := editorClient(t, router, owner)
	batch := `{"protocol_version":1,"base_revision":0,"batch_id":"` + retryBatchID + `","client_id":"` + client + `","updates":[{"changes":[[0,"private draft"]]}]}`
	first := browserCall(router, http.MethodPost, editRoom+"/updates", batch, owner)
	retry := browserCall(router, http.MethodPost, editRoom+"/updates", batch, owner)
	if first.Code != http.StatusOK || retry.Code != http.StatusOK || first.Body.String() != retry.Body.String() {
		t.Fatalf("idempotent batch response changed: %d %d", first.Code, retry.Code)
	}
	if invalid := browserCall(router, http.MethodPost, editRoom+"/updates", `[]`, owner); invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid batch status: %d", invalid.Code)
	}

	accepted := checkClientMetricsReports(t, router, owner, client)
	const fallbackMessage = "client reported SSE fallback"
	fallback := assertRequestLog(t, logs, accepted, fallbackMessage, "192.0.2.1")
	var roomID string
	if err := db.QueryRowContext(t.Context(), "SELECT id FROM rooms WHERE alias=$1", "updates-demo").Scan(&roomID); err != nil {
		t.Fatal(err)
	}
	if logs.FilterMessage(fallbackMessage).Len() != 1 || fallback["room_id"] != roomID || fallback["client_id"] != client {
		t.Fatalf("unexpected SSE fallback logs: %v", logs.FilterMessage(fallbackMessage).All())
	}

	scrape := browserCall(router, http.MethodGet, cfg.Metrics.Path, "", nil)
	if scrape.Code != http.StatusOK || scrape.Header().Get("Cache-Control") != noStore {
		t.Fatalf("custom scrape status: %d", scrape.Code)
	}
	for _, sample := range []string{
		`potampad_batches_total{transport="http",outcome="committed",reason=""} 1`,
		`potampad_batches_total{transport="http",outcome="duplicate",reason=""} 1`,
		`potampad_batches_total{transport="http",outcome="rejected",reason="invalid_request"} 1`,
		`potampad_batch_duration_seconds_bucket{transport="http",le="+Inf"} 2`,
		`potampad_batch_duration_seconds_count{transport="http"} 2`,
		`potampad_db_pool_max{driver="sqlite"} `,
		`potampad_db_pool_wait_seconds_total{driver="sqlite"} `,
		`potampad_client_echo_duration_seconds_bucket{le="0.25"} 1`,
		`potampad_client_echo_duration_seconds_bucket{le="+Inf"} 2`,
		`potampad_client_pending_age_seconds_count 1`,
		`potampad_client_sse_fallback_total 1`,
		`potampad_client_stale_retry_total 2`,
	} {
		if !strings.Contains(scrape.Body.String(), sample) {
			t.Errorf("missing sample %s", sample)
		}
	}
	for _, value := range []string{client, owner.Value, "private draft", "updates-demo"} {
		if strings.Contains(scrape.Body.String(), value) {
			t.Fatal("scrape exposed request data")
		}
	}

	cfg.Metrics.Enabled = false
	disabled := roomRouterForDatabase(t, cfg, db, true)
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, cfg.Metrics.Path},
		{http.MethodPost, editRoom + "/sync-metrics"},
	} {
		if response := browserCall(disabled, call.method, call.path, "", owner); response.Code != http.StatusNotFound {
			t.Errorf("disabled metrics %s returned %d", call.path, response.Code)
		}
	}
}

func checkClientMetricsReports(t *testing.T, router http.Handler, owner *http.Cookie, client string) *httptest.ResponseRecorder {
	t.Helper()
	reportPath := editRoom + "/sync-metrics"
	report := `{"client_id":"` + client + `","echo_ms":[200,800],"pending_age_ms":2300,"sse_fallback":1,"stale_retries":2}`
	for _, scenario := range []struct {
		body   string
		cookie *http.Cookie
		status int
	}{
		{report, nil, http.StatusUnauthorized},
		{strings.Replace(report, client, retryBatchID, 1), owner, http.StatusForbidden},
		{strings.Replace(report, "[200,800]", "[-1]", 1), owner, http.StatusBadRequest},
		{strings.Replace(report, "2300", "86400001", 1), owner, http.StatusBadRequest},
		{`{"client_id":"` + client + `","sse_fallback":0}`, owner, http.StatusNoContent},
	} {
		if response := browserCall(router, http.MethodPost, reportPath, scenario.body, scenario.cookie); response.Code != scenario.status {
			t.Errorf("report status = %d, want %d", response.Code, scenario.status)
		}
	}
	accepted := browserCall(router, http.MethodPost, reportPath, report, owner)
	if accepted.Code != http.StatusNoContent {
		t.Fatalf("fallback report status = %d, want %d", accepted.Code, http.StatusNoContent)
	}
	return accepted
}
