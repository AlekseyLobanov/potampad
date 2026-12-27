package transport

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	adminMetricsPath        = adminPath + "/metrics"
	adminMetricsHistoryPath = adminMetricsPath + "/history"
	maxMetricFilterBytes    = 8192
)

type adminMetricSnapshot struct {
	metricsHistoryStatus
	Enabled                  bool              `json:"enabled"`
	HistoryConfiguredEnabled bool              `json:"history_configured_enabled"`
	Path                     string            `json:"path"`
	Sources                  map[string]string `json:"sources"`
	HistoryEnabled           bool              `json:"history_enabled"`
	SampleIntervalMS         int64             `json:"sample_interval_ms"`
	RetentionMS              int64             `json:"retention_ms"`
	MaxMemoryBytes           int               `json:"max_memory_bytes"`
	Series                   []metricPoint     `json:"series"`
}

func (h *adminHTTP) getMetrics(c *gin.Context) {
	if _, _, ok := h.authenticate(c, false); !ok {
		return
	}
	cfg := h.metricsConfig.History
	result := adminMetricSnapshot{
		Enabled: h.metrics != nil, HistoryEnabled: h.metrics != nil && h.metrics.history != nil,
		HistoryConfiguredEnabled: cfg.Enabled, Path: h.metricsConfig.Endpoint(), Sources: h.metricsConfig.Sources,
		SampleIntervalMS: cfg.SampleInterval.Milliseconds(), RetentionMS: cfg.Retention.Milliseconds(), MaxMemoryBytes: cfg.MaxMemoryBytes, Series: []metricPoint{},
	}
	if result.Sources == nil {
		result.Sources = map[string]string{}
	}
	if h.metrics != nil {
		now := time.Now().UTC()
		if h.metrics.history != nil {
			result.metricsHistoryStatus, result.Series = h.metrics.history.current(now)
		}
		if len(result.Series) == 0 {
			result.Series, _ = h.metrics.catalog.intern(readExposition(h.metrics.exposition()))
			result.CollectedAt = &now
		}
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *adminHTTP) getMetricsHistory(c *gin.Context) {
	if _, _, ok := h.authenticate(c, false); !ok {
		return
	}
	c.Header("Cache-Control", noStore)
	from, fromErr := time.Parse(time.RFC3339Nano, c.Query("from"))
	to, toErr := time.Parse(time.RFC3339Nano, c.Query("to"))
	step, stepErr := time.ParseDuration(c.DefaultQuery("step", h.metricsConfig.History.SampleInterval.String()))
	if fromErr != nil || toErr != nil || stepErr != nil || !to.After(from) || step < time.Millisecond || len(c.Query("metrics")) > maxMetricFilterBytes {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid metrics range, step or metric filter")
		return
	}
	var names []string
	if filter := c.Query("metrics"); filter != "" {
		names = strings.Split(filter, ",")
	}
	result := metricsRange{Timestamps: []time.Time{}, Series: []metricSeries{}, StepMS: max(step.Milliseconds(), h.metricsConfig.History.SampleInterval.Milliseconds())}
	if h.metrics != nil && h.metrics.history != nil {
		result = h.metrics.history.query(time.Now(), from, to, result.StepMS, names)
	}
	writeRoomJSON(c, http.StatusOK, result)
}
