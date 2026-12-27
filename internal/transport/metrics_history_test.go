package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestMetricExposition(t *testing.T) {
	text := `# TYPE test_duration histogram
# HELP test_duration Example.
test_duration_bucket{transport="ws",le="+Inf"} 3
test_duration_sum{transport="ws"} 1.2
test_duration_count{transport="ws"} 3
# TYPE test_missing gauge
test_missing{label="quote\" comma, newline\n"} NaN
# TYPE test_gauge gauge
test_gauge 0
malformed
wrong{bad} 1
wrong{label="value"INVALID} 1
wrong 1x
`
	points := readExposition(text)
	if len(points) != 5 || points[0].Type != "histogram" || points[0].Labels["le"] != "+Inf" || points[3].Labels["label"] != "quote\" comma, newline\n" {
		t.Fatalf("bad parse %+v", points)
	}
	if !math.IsNaN(float64(points[3].Value)) || points[4].Value != 0 {
		t.Fatalf("unavailable and zero samples lost: %+v", points)
	}
	encoded, err := json.Marshal(points)
	if err != nil || !strings.Contains(string(encoded), `"value":null`) || !strings.Contains(string(encoded), `"value":0`) {
		t.Fatalf("bad JSON %s %v", encoded, err)
	}
	if got := histogramName("test_duration_sum"); got != "test_duration" {
		t.Fatalf("family %s", got)
	}
}

func newTestHistory(memory int, retention time.Duration) *metricsHistory {
	return newMetricsHistory(config.MetricsHistory{Enabled: true, SampleInterval: time.Second, Retention: retention, MaxMemoryBytes: memory}, newMetricCatalog())
}

func TestMetricsHistoryBounds(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Millisecond)
	history := newTestHistory(10_000, 3*time.Second)
	for i := range 10 {
		now := start.Add(time.Duration(i) * time.Second)
		history.append(now, readExposition(fmt.Sprintf("# TYPE test_gauge gauge\ntest_gauge %d\n", i)))
		status := history.status(now)
		if status.UsedMemoryBytes > history.cfg.MaxMemoryBytes || status.NewestAt == nil || status.NewestAt.Before(now) {
			t.Fatalf("unexpected bounds %+v", status)
		}
	}
	end := start.Add(9 * time.Second)
	status := history.status(end)
	if status.Limit != "time" || status.OldestAt == nil || !status.OldestAt.Equal(start.Add(6*time.Second)) {
		t.Fatalf("time eviction %+v", status)
	}
	result := history.query(end, start, end, 1000, nil)
	if len(result.Timestamps) != 4 || len(result.Series) != 1 || result.Series[0].Values[0] != 6 || result.Series[0].Values[3] != 9 {
		t.Fatalf("unexpected result %+v", result)
	}
	if empty := history.query(end.Add(5*time.Second), start, end, 1000, nil); len(empty.Timestamps) != 0 || empty.OldestAt != nil {
		t.Fatalf("expired frames returned %+v", empty)
	}
}

func TestMetricsHistoryMemoryAndMissing(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Millisecond)
	history := newTestHistory(10_000, time.Hour)
	points := benchmarkMetricPoints(600)
	for i := range 5 {
		now := start.Add(time.Duration(i) * time.Second)
		history.append(now, points)
		status := history.status(now)
		if status.UsedMemoryBytes > 10_000 || status.NewestAt == nil || !status.NewestAt.Equal(now) {
			t.Fatalf("small history cannot retain full sample or exceeded cap %+v", status)
		}
	}
	end := start.Add(4 * time.Second)
	status := history.status(end)
	if status.Limit != "memory" || status.OldestAt == nil || status.OldestAt.Before(end.Add(-time.Second)) {
		t.Fatalf("old frames retained with small budget %+v", status)
	}
	for _, budget := range []int{1, 10} {
		tooSmall := newTestHistory(budget, time.Hour)
		tooSmall.append(start, points)
		if status := tooSmall.status(start); status.UsedMemoryBytes > budget || status.NewestAt != nil || status.Limit != "memory" || status.CollectedAt == nil {
			t.Fatalf("too-small status %+v", status)
		}
	}

	history = newTestHistory(10_000, time.Hour)
	history.append(start, readExposition("# TYPE g gauge\ng 4\n"))
	history.append(start.Add(time.Second), readExposition("# TYPE g gauge\ng 5\n# TYPE h histogram\nh_bucket{le=\"+Inf\"} 2\n"))
	history.append(start.Add(2*time.Second), readExposition("# TYPE g gauge\ng NaN\n"))
	result := history.query(start.Add(2*time.Second), start, start.Add(2*time.Second), 1000, []string{"h"})
	if len(result.Series) != 1 || len(result.Series[0].Values) != 3 || !math.IsNaN(float64(result.Series[0].Values[0])) || result.Series[0].Values[1] != 2 || !math.IsNaN(float64(result.Series[0].Values[2])) {
		t.Fatalf("missing/dynamic observations %+v", result)
	}
	if result := history.query(start, start.Add(time.Hour), start.Add(2*time.Hour), 1000, nil); len(result.Timestamps) != 0 {
		t.Fatal("outside history was fabricated")
	}
}

func TestMetricsHistoryBoundedRangeAndReadWrite(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Millisecond)
	h := newTestHistory(3_000_000, time.Hour)
	points := benchmarkMetricPoints(200)
	const frames = 1000
	for i := range frames {
		h.append(start.Add(time.Duration(i)*time.Second), points)
	}
	end := start.Add((frames - 1) * time.Second)
	result := h.query(end, start, end, 1, nil)
	if len(result.Timestamps) > maxHistoryPoints || len(result.Series)*len(result.Timestamps) > maxHistoryValues || len(result.Series) != len(points) || result.StepMS < 1000 {
		t.Fatalf("unbounded range: %d x %d step %d", len(result.Series), len(result.Timestamps), result.StepMS)
	}
	var work sync.WaitGroup
	for range 3 {
		work.Go(func() {
			for range 20 {
				_ = h.query(end, start, end, 1000, []string{"test_gauge"})
				_ = h.status(end)
			}
		})
	}
	work.Go(func() {
		for i := range 20 {
			h.append(end.Add(time.Duration(i+1)*time.Second), points)
		}
	})
	work.Wait()
}

func metricQuery(from, to time.Time) string {
	q := url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}, "step": {"1s"}}
	return adminMetricsHistoryPath + "?" + q.Encode()
}

func TestAdminMetricsHistory(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Metrics.Path = "/observations"
	cfg.Metrics.History.SampleInterval = time.Millisecond
	repo := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	service, err := room.NewService(room.Config{Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, zap.NewNop(), repo)
	if err != nil {
		t.Fatal(err)
	}
	administrator := admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, repo)
	router, run := NewManagedAppRouter(cfg, db, service, administrator, nil, nil, storage.NewReadiness(cfg.Database.Driver, db, zap.NewNop()), zap.NewNop(), repo)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("metrics worker did not stop")
		}
	})
	cookie := responseCookie(t, browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	from := time.Now().Add(-time.Minute)
	path := metricQuery(from, time.Now().Add(time.Minute))
	for _, endpoint := range []string{adminMetricsPath, path} {
		if got := browserCall(router, http.MethodGet, endpoint, "", nil); got.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s: %d", endpoint, got.Code)
		}
	}
	snapshot := awaitAdminMetricSnapshot(t, router, cookie)
	checkMetricSnapshot(t, snapshot, cfg)
	scrape := browserCall(router, http.MethodGet, cfg.Metrics.Path, "", nil)
	if scrape.Code != http.StatusOK {
		t.Fatalf("scrape status %d", scrape.Code)
	}
	current := readExposition(scrape.Body.String())
	if len(current) != len(snapshot.Series) {
		t.Fatalf("different exporter/current series: %d vs %d", len(current), len(snapshot.Series))
	}
	response := browserCall(router, http.MethodGet, path, "", cookie)
	var result metricsRange
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK || len(result.Timestamps) == 0 || len(result.Series) != len(current) {
		t.Fatalf("range invalid %d: %v", response.Code, err)
	}
	for _, invalid := range []string{adminMetricsHistoryPath, strings.Replace(path, "step=1s", "step=bad", 1), adminMetricsHistoryPath + "?from=2020-01-01T00:00:00Z&to=2019-01-01T00:00:00Z"} {
		if got := browserCall(router, http.MethodGet, invalid, "", cookie); got.Code != http.StatusBadRequest {
			t.Fatalf("invalid range accepted %s: %d", invalid, got.Code)
		}
	}
	browserCall(router, http.MethodDelete, adminSessionPath, "", cookie)
	if got := browserCall(router, http.MethodGet, path, "", cookie); got.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session accepted: %d", got.Code)
	}
}

func checkMetricSnapshot(t *testing.T, snapshot adminMetricSnapshot, cfg config.Config) {
	t.Helper()
	if !snapshot.Enabled || !snapshot.HistoryEnabled || snapshot.MaxMemoryBytes != 3_000_000 || snapshot.Sources["metrics.history.max_memory"] != "toml" || snapshot.Path != cfg.Metrics.Path || len(snapshot.Series) == 0 {
		t.Fatalf("snapshot metadata %+v", snapshot)
	}
}

func awaitAdminMetricSnapshot(t *testing.T, router http.Handler, cookie *http.Cookie) adminMetricSnapshot {
	t.Helper()
	var snapshot adminMetricSnapshot
	deadline := time.Now().Add(time.Second)
	for {
		response := browserCall(router, http.MethodGet, adminMetricsPath, "", cookie)
		if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil || response.Code != http.StatusOK || response.Header().Get("Cache-Control") != noStore {
			t.Fatalf("snapshot %d: %s %v", response.Code, response.Body, err)
		}
		if snapshot.NewestAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no sample collected")
		}
		time.Sleep(time.Millisecond)
	}
	return snapshot
}

func TestAdminMetricsDisabled(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	for _, scenario := range []struct{ enabled, history bool }{{false, false}, {false, true}, {true, false}} {
		enabled := scenario.enabled
		cfg.Metrics.Enabled = enabled
		cfg.Metrics.History.Enabled = scenario.history
		router := roomRouterForDatabase(t, cfg, db, true)
		cookie := responseCookie(t, browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
		response := browserCall(router, http.MethodGet, adminMetricsPath, "", cookie)
		var snapshot adminMetricSnapshot
		if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil || response.Code != http.StatusOK || snapshot.Enabled != enabled || snapshot.HistoryEnabled || snapshot.HistoryConfiguredEnabled != scenario.history || (len(snapshot.Series) > 0) != enabled {
			t.Fatalf("disabled metadata: %+v %v status %d", snapshot, err, response.Code)
		}
		response = browserCall(router, http.MethodGet, metricQuery(time.Now().Add(-time.Hour), time.Now()), "", cookie)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"timestamps":[]`) {
			t.Fatalf("disabled history %d %s", response.Code, response.Body)
		}
	}
}

func benchmarkMetricPoints(count int) []metricPoint {
	points := make([]metricPoint, count)
	for i := range points {
		label := fmt.Sprint(i)
		key := fmt.Sprintf("test_gauge{index=%q}", label)
		definition := metricDefinition{Name: "test_gauge", Labels: map[string]string{"index": label}, Type: "gauge", key: key}
		points[i] = metricPoint{metricDefinition: definition, Value: metricNumber(i)}
	}
	return points
}

// BenchmarkMetricsHistory uses a 700-series catalogue and fills each budget.
// Construction is excluded from append/query measurements.
func BenchmarkMetricsHistory(b *testing.B) {
	for _, test := range []struct {
		name   string
		budget int
	}{{"256KB", 256_000}, {"3MB", 3_000_000}, {"10MB", 10_000_000}, {"100MB", 100_000_000}} {
		b.Run(test.name, func(b *testing.B) {
			history := newMetricsHistory(config.MetricsHistory{Enabled: true, SampleInterval: time.Second, Retention: 365 * 24 * time.Hour, MaxMemoryBytes: test.budget}, newMetricCatalog())
			points := benchmarkMetricPoints(700)
			start := time.Now().UTC().Truncate(time.Millisecond)
			frames := test.budget / (len(points)*metricValueBytes + metricFrameBytes)
			for i := range frames {
				history.append(start.Add(time.Duration(i)*time.Second), points)
			}
			end := start.Add(time.Duration(frames) * time.Second)
			b.Run("append", func(b *testing.B) {
				b.ReportAllocs()
				now := end
				for b.Loop() {
					history.append(now, points)
					now = now.Add(time.Second)
				}
				b.ReportMetric(float64(history.usedBytes()), "retained-bytes")
				end = now
			})
			b.Run("range", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					_ = history.query(end, start, end, 1000, nil)
				}
			})
			b.Run("range-json", func(b *testing.B) {
				b.ReportAllocs()
				var size int
				for b.Loop() {
					raw, err := json.Marshal(history.query(end, start, end, 1000, nil))
					if err != nil {
						b.Fatal(err)
					}
					size = len(raw)
				}
				b.ReportMetric(float64(size), "response-bytes")
			})
		})
	}
}
