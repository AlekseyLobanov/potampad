package runtimeconfig

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	startupIndex = iota
	timerIndex
	adminIndex
)

type metrics struct {
	mu          sync.Mutex
	runs        [3][2]uint64
	fields      uint64
	applied     int
	lastSuccess int64
	buckets     [10]uint64
	count       uint64
	seconds     float64
}

func refreshBuckets() [10]float64 {
	return [10]float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 2, 5, 10}
}

func (m *metrics) record(trigger string, success bool, applied int, duration time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	triggerIndex := map[string]int{startupTrigger: startupIndex, timerTrigger: timerIndex, adminTrigger: adminIndex}[trigger]
	result := 0
	if success {
		result = 1
		m.lastSuccess = time.Now().Unix()
	}
	m.runs[triggerIndex][result]++
	m.applied = applied
	if applied > 0 {
		m.fields += uint64(applied)
	}
	m.count++
	m.seconds += duration.Seconds()
	for i, upper := range refreshBuckets() {
		if duration.Seconds() <= upper {
			m.buckets[i]++
			break
		}
	}
}

// WriteMetrics appends a consistent, bounded-label Prometheus exposition.
func (p *Provider) WriteMetrics(out *strings.Builder) {
	m := &p.metrics
	m.mu.Lock()
	defer m.mu.Unlock()
	out.WriteString("# TYPE potampad_config_refresh_runs_total counter\n")
	for ti, trigger := range []string{startupTrigger, timerTrigger, adminTrigger} {
		for ri, result := range []string{"failure", "success"} {
			fmt.Fprintf(out, "potampad_config_refresh_runs_total{trigger=%q,result=%q} %d\n", trigger, result, m.runs[ti][ri])
		}
	}
	fmt.Fprintf(out, "# TYPE potampad_config_refresh_fields_applied_total counter\npotampad_config_refresh_fields_applied_total %d\n# TYPE potampad_config_refresh_fields_applied gauge\npotampad_config_refresh_fields_applied %d\n# TYPE potampad_config_last_success_timestamp_seconds gauge\npotampad_config_last_success_timestamp_seconds %d\n", m.fields, m.applied, m.lastSuccess)
	revision := int64(0)
	if active := p.current.Load(); active != nil {
		revision = active.Version
	}
	fmt.Fprintf(out, "# TYPE potampad_config_active_revision gauge\npotampad_config_active_revision %d\n# TYPE potampad_config_refresh_duration_seconds histogram\n", revision)
	var count uint64
	for i, upper := range refreshBuckets() {
		count += m.buckets[i]
		fmt.Fprintf(out, "potampad_config_refresh_duration_seconds_bucket{le=%q} %d\n", fmt.Sprint(upper), count)
	}
	fmt.Fprintf(out, "potampad_config_refresh_duration_seconds_bucket{le=\"+Inf\"} %d\npotampad_config_refresh_duration_seconds_count %d\npotampad_config_refresh_duration_seconds_sum %g\n", m.count, m.count, m.seconds)
}
