package transport

import (
	"context"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
)

const (
	metricValueBytes       = 8
	metricFrameBytes       = 32 // int64 timestamp and a slice header on a 64-bit platform
	historyHeaderBytes     = 256
	historyFrameAllocation = 16
	maxHistoryPoints       = 1200
	minHistoryPoints       = 2
	maxHistoryValues       = 200_000
)

type metricsFrame struct {
	at     int64
	values []metricNumber
}

// metricsHistory uses a dense circular buffer and a shared exporter catalogue. Late
// series append to the catalogue, and older frames represent those as missing.
// Allocated frame capacity and numeric samples count against the history limit.
// Shared fixed descriptor metadata and ephemeral query/collector allocations
// are exporter overhead, separate from the retained-history budget.
type metricsHistory struct {
	mu                      sync.Mutex
	cfg                     config.MetricsHistory
	catalog                 *metricCatalog
	frames                  []metricsFrame
	head, count, valueBytes int
	collectedAt             *time.Time
	limit                   string
}

type metricsHistoryStatus struct {
	UsedMemoryBytes int        `json:"used_memory_bytes"`
	OldestAt        *time.Time `json:"oldest_at"`
	NewestAt        *time.Time `json:"newest_at"`
	CollectedAt     *time.Time `json:"collected_at"`
	Limit           string     `json:"limit"`
}

type metricsRange struct {
	Timestamps []time.Time    `json:"timestamps"`
	Series     []metricSeries `json:"series"`
	StepMS     int64          `json:"step_ms"`
	OldestAt   *time.Time     `json:"oldest_at"`
	NewestAt   *time.Time     `json:"newest_at"`
}

func newMetricsHistory(cfg config.MetricsHistory, catalog *metricCatalog) *metricsHistory {
	return &metricsHistory{cfg: cfg, catalog: catalog}
}

func (h *metricsHistory) usedBytes() int {
	if len(h.frames) == 0 {
		return 0
	}
	return historyHeaderBytes + len(h.frames)*metricFrameBytes + h.valueBytes
}

func (h *metricsHistory) at(index int) *metricsFrame {
	return &h.frames[(h.head+index)%len(h.frames)]
}

func (h *metricsHistory) evict() {
	frame := h.at(0)
	h.valueBytes -= len(frame.values) * metricValueBytes
	*frame = metricsFrame{}
	h.head = (h.head + 1) % len(h.frames)
	h.count--
}

func (h *metricsHistory) prune(now int64) {
	cutoff := now - h.cfg.Retention.Milliseconds()
	for h.count > 0 && h.at(0).at < cutoff {
		h.evict()
		h.limit = "time"
	}
}

func (h *metricsHistory) resize(size int) {
	frames := make([]metricsFrame, size)
	for i := range h.count {
		frames[i] = *h.at(i)
	}
	h.frames, h.head = frames, 0
}

// reserve keeps space for a single dense frame, growing the ring gradually.
// It may shrink when the shared catalogue grows; only retained allocations are counted.
func (h *metricsHistory) reserve(frameBytes int) bool {
	budget := h.cfg.MaxMemoryBytes - historyHeaderBytes
	if budget < frameBytes+metricFrameBytes {
		h.limit = "memory"
		return false
	}
	maxSlots := min(budget/(frameBytes+metricFrameBytes), int(h.cfg.Retention/h.cfg.SampleInterval)+1)
	target := len(h.frames)
	if target == 0 {
		target = min(historyFrameAllocation, maxSlots)
	} else if h.count == target && target < maxSlots {
		target = min(target+target, maxSlots)
	}
	target = min(target, maxSlots)
	for h.count > 0 && (h.count >= target || h.valueBytes+frameBytes+target*metricFrameBytes > budget) {
		h.evict()
		h.limit = "memory"
	}
	if target != len(h.frames) {
		h.resize(target)
	}
	return true
}

func (h *metricsHistory) append(now time.Time, points []metricPoint) {
	h.mu.Lock()
	defer h.mu.Unlock()
	at := now.UnixMilli()
	h.prune(at)
	now = now.UTC()
	h.collectedAt = &now
	if h.count > 0 && at <= h.at(h.count-1).at {
		return
	}
	points, count := h.catalog.intern(points)
	if len(points) == 0 || !h.reserve(count*metricValueBytes) {
		return
	}
	values := make([]metricNumber, count)
	for i := range values {
		values[i] = metricNumber(math.NaN())
	}
	for _, point := range points {
		values[point.index] = point.Value
	}
	*h.at(h.count) = metricsFrame{at: at, values: values}
	h.count++
	h.valueBytes += len(values) * metricValueBytes
}

func (h *metricsHistory) statusLocked() metricsHistoryStatus {
	status := metricsHistoryStatus{UsedMemoryBytes: h.usedBytes(), CollectedAt: h.collectedAt, Limit: h.limit}
	if h.count > 0 {
		oldest, newest := time.UnixMilli(h.at(0).at).UTC(), time.UnixMilli(h.at(h.count-1).at).UTC()
		status.OldestAt, status.NewestAt = &oldest, &newest
	}
	return status
}

func (h *metricsHistory) status(now time.Time) metricsHistoryStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prune(now.UnixMilli())
	return h.statusLocked()
}

// current reuses the most recent collected sample so dashboard polling cannot
// trigger another expensive exposition when the sampler is running normally.
func (h *metricsHistory) current(now time.Time) (metricsHistoryStatus, []metricPoint) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prune(now.UnixMilli())
	status := h.statusLocked()
	if h.count == 0 || status.CollectedAt.UnixMilli() != status.NewestAt.UnixMilli() {
		return status, nil
	}
	frame := h.at(h.count - 1)
	definitions := h.catalog.snapshot()
	points := make([]metricPoint, len(frame.values))
	for i, value := range frame.values {
		points[i] = metricPoint{metricDefinition: definitions[i], Value: value, index: i}
	}
	return status, points
}

func (h *metricsHistory) query(now, from, to time.Time, stepMS int64, names []string) metricsRange {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prune(now.UnixMilli())
	status := h.statusLocked()
	result := metricsRange{Timestamps: []time.Time{}, Series: []metricSeries{}, OldestAt: status.OldestAt, NewestAt: status.NewestAt, StepMS: max(stepMS, h.cfg.SampleInterval.Milliseconds())}
	if h.count == 0 {
		return result
	}
	start := max(from.UnixMilli(), h.at(0).at)
	end := min(to.UnixMilli(), h.at(h.count-1).at)
	if end < start {
		return result
	}
	definitions := h.catalog.snapshot()
	selected := selectCatalog(definitions, names)
	if len(selected) == 0 {
		return result
	}
	pointLimit := max(minHistoryPoints, min(maxHistoryPoints, maxHistoryValues/len(selected)))
	intervals := int64(pointLimit - 1)
	result.StepMS = max(result.StepMS, (end-start+intervals-1)/intervals)
	frameIndices := h.selectFrames(start, end, result.StepMS)
	result.Timestamps = make([]time.Time, 0, len(frameIndices))
	for _, index := range frameIndices {
		result.Timestamps = append(result.Timestamps, time.UnixMilli(h.at(index).at).UTC())
	}
	for _, index := range selected {
		series := metricSeries{metricDefinition: definitions[index], Values: make([]metricNumber, len(frameIndices))}
		for i, frameIndex := range frameIndices {
			values := h.at(frameIndex).values
			series.Values[i] = metricNumber(math.NaN())
			if index < len(values) {
				series.Values[i] = values[index]
			}
		}
		result.Series = append(result.Series, series)
	}
	return result
}

func selectCatalog(definitions []metricDefinition, names []string) []int {
	selected := make([]int, 0, len(definitions))
	for i, def := range definitions {
		if len(names) == 0 || slices.Contains(names, def.Name) || def.Type == metricHistogram && slices.Contains(names, histogramName(def.Name)) {
			selected = append(selected, i)
		}
	}
	return selected
}

func histogramName(name string) string {
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if family, ok := strings.CutSuffix(name, suffix); ok {
			return family
		}
	}
	return name
}

func (h *metricsHistory) selectFrames(start, end, step int64) []int {
	indices := make([]int, 0, min(h.count, maxHistoryPoints))
	var previous int64 = -1
	for i := range h.count {
		at := h.at(i).at
		if at < start {
			continue
		}
		if at > end {
			break
		}
		bucket := (at - start) / step
		if bucket == previous {
			indices[len(indices)-1] = i
			continue
		}
		indices = append(indices, i)
		previous = bucket
	}
	return indices
}

func (m *serviceMetrics) runHistory(ctx context.Context) {
	if m.history == nil || ctx.Err() != nil {
		return
	}
	collect := func() { m.history.append(time.Now(), readExposition(m.exposition())) }
	collect()
	ticker := time.NewTicker(m.history.cfg.SampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			collect()
		}
	}
}

// run owns the cached dependency sampling worker and history sampler. Both
// always stop before returning, including when history has been disabled.
func (m *serviceMetrics) run(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.extra.start(ctx)
	}()
	m.runHistory(ctx)
	<-done
}
