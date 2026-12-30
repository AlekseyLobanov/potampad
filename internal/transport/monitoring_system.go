package transport

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime/metrics"
	"strings"
	"time"
)

func (m *monitoringMetrics) writeSystem(out *strings.Builder) {
	metricScalar(out, "potampad_process_uptime_seconds", "gauge", "Time elapsed since monitoring initialization in seconds.", "", time.Since(m.startedAt).Seconds())
	diskPath := "."
	if m.cfg.Driver == "sqlite" {
		diskPath = filepath.Dir(m.cfg.SQLitePath)
	}
	cpu, rss, free, total := processResources(diskPath)
	metricScalar(out, "potampad_process_cpu_seconds_total", metricCounter, "Process CPU time consumed in seconds.", "", cpu)
	metricScalar(out, "potampad_process_resident_memory_bytes", "gauge", "Process resident memory in bytes.", "", rss)
	metricScalar(out, "potampad_disk_free_bytes", "gauge", "Available bytes on the local data volume.", "", free)
	metricScalar(out, "potampad_disk_total_bytes", "gauge", "Total bytes on the local data volume.", "", total)
	samples := []metrics.Sample{
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/sched/goroutines:goroutines"},
		{Name: "/gc/cycles/total:gc-cycles"},
		{Name: "/sched/pauses/total/gc:seconds"},
	}
	metrics.Read(samples)
	metricScalar(out, "potampad_go_heap_bytes", "gauge", "Go heap object allocation size in bytes.", "", metricUint(samples[0]))
	metricScalar(out, "potampad_go_goroutines", "gauge", "Current Go goroutines.", "", metricUint(samples[1]))
	metricScalar(out, "potampad_go_gc_cycles_total", metricCounter, "Completed Go GC cycles.", "", metricUint(samples[2]))
	metricScalar(out, "potampad_go_gc_pause_seconds_total", metricCounter, "Approximate cumulative Go GC pauses in seconds from runtime histogram midpoints.", "", metricPauseSeconds(samples[3]))
}

func metricUint(sample metrics.Sample) float64 {
	if sample.Value.Kind() != metrics.KindUint64 {
		return math.NaN()
	}
	return float64(sample.Value.Uint64())
}

// The runtime provides cumulative GC pause buckets. Approximate the sum with
// bucket midpoints, retaining monotonicity and avoiding stop-the-world scans.
func metricPauseSeconds(sample metrics.Sample) float64 {
	if sample.Value.Kind() != metrics.KindFloat64Histogram {
		return math.NaN()
	}
	histogram := sample.Value.Float64Histogram()
	var sum float64
	for i, count := range histogram.Counts {
		low, high := max(0, histogram.Buckets[i]), histogram.Buckets[i+1]
		if math.IsInf(high, 1) {
			high = low
		}
		sum += float64(count) * (low + (high-low)/2)
	}
	return sum
}

func (m *monitoringMetrics) start(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	m.measureReadiness(ctx)
	m.measureDatabaseSize(ctx)
	readiness := time.NewTicker(readinessInterval)
	sizes := time.NewTicker(storageInterval)
	defer readiness.Stop()
	defer sizes.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-readiness.C:
			m.measureReadiness(ctx)
		case <-sizes.C:
			m.measureDatabaseSize(ctx)
		}
	}
}

func (m *monitoringMetrics) measureReadiness(ctx context.Context) {
	if m.ready == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	var ready, overall float64
	if m.diagnostic != nil {
		snapshot := m.diagnostic.Readiness(ctx)
		if snapshot.Ready {
			overall = 1
		}
		if snapshot.Checks["database"].Status == "ok" && snapshot.Checks["migrations"].Status == "ok" {
			ready = 1
		}
	} else if m.ready(ctx) == nil {
		ready = 1
		overall = 1
	}
	m.databaseMu.Lock()
	m.database.ready = ready
	m.overallReady = overall
	m.databaseMu.Unlock()
}

func (m *monitoringMetrics) measureDatabaseSize(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	var bytes, walBytes float64
	var ok bool
	switch m.cfg.Driver {
	case "sqlite":
		bytes, walBytes, ok = sqliteFileSizes(m.cfg.SQLitePath)
	case "postgres":
		if m.db == nil {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		var size int64
		if err := m.db.QueryRowContext(ctx, "SELECT pg_database_size(current_database())").Scan(&size); err == nil {
			bytes, walBytes, ok = float64(size), math.NaN(), true
		}
	}
	if ok {
		m.databaseMu.Lock()
		m.database.bytes = bytes
		m.database.walBytes = walBytes
		m.database.measuredAt = float64(time.Now().Unix())
		m.databaseMu.Unlock()
	}
}

func sqliteFileSizes(path string) (bytes, walBytes float64, ok bool) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, false
	}
	wal, err := os.Stat(path + "-wal")
	if err == nil {
		walBytes = float64(wal.Size())
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, 0, false
	}
	return float64(info.Size()), walBytes, true
}

func (m *monitoringMetrics) writeDatabase(out *strings.Builder) {
	m.databaseMu.Lock()
	snapshot := m.database
	overall := m.overallReady
	m.databaseMu.Unlock()
	if m.diagnostic != nil {
		database, ready := m.diagnostic.CurrentReadiness()
		snapshot.ready, overall = 0, 0
		if database {
			snapshot.ready = 1
		}
		if ready {
			overall = 1
		}
	}
	labels := fmt.Sprintf("{driver=%q}", m.cfg.Driver)
	metricScalar(out, "potampad_ready", "gauge", "Most recent sampled application readiness.", "", overall)
	metricScalar(out, "potampad_database_ready", "gauge", "Most recent cached database readiness result.", "", snapshot.ready)
	metricScalar(out, "potampad_database_size_bytes", "gauge", "Most recent database size in bytes, excluding SQLite WAL.", labels, snapshot.bytes)
	metricScalar(out, "potampad_database_wal_bytes", "gauge", "Most recent SQLite WAL file size in bytes; unavailable for PostgreSQL.", labels, snapshot.walBytes)
	metricScalar(out, "potampad_database_size_last_success_timestamp_seconds", "gauge", "Unix timestamp of the last successful database size measurement.", "", snapshot.measuredAt)
	if m.db != nil {
		stats := m.db.Stats()
		metricScalar(out, "potampad_db_pool_open", "gauge", "Currently open database connections.", labels, stats.OpenConnections)
		metricScalar(out, "potampad_db_pool_idle", "gauge", "Currently idle database connections.", labels, stats.Idle)
	}
}
