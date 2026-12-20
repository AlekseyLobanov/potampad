package transport

import (
	"net/http"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	maxClientMetricSamples = 256
	maxClientMetricBody    = 4 << 10
)

type clientSyncReport struct {
	ClientID     string  `json:"client_id"`
	EchoMS       []int64 `json:"echo_ms"`
	PendingAgeMS *int64  `json:"pending_age_ms"`
	SSEFallback  uint64  `json:"sse_fallback"`
	StaleRetries uint64  `json:"stale_retries"`
}

func (r clientSyncReport) valid() bool {
	if len(r.EchoMS) > maxClientMetricSamples || r.SSEFallback > 1 ||
		r.StaleRetries > maxClientMetricSamples {
		return false
	}
	const maxAgeMS = int64(24 * time.Hour / time.Millisecond)
	if r.PendingAgeMS != nil && (*r.PendingAgeMS < 0 || *r.PendingAgeMS > maxAgeMS) {
		return false
	}
	for _, ms := range r.EchoMS {
		if ms < 0 || ms > maxAgeMS {
			return false
		}
	}
	return true
}

func (h *roomHTTP) reportSyncMetrics(c *gin.Context) {
	if h.metrics == nil {
		c.Status(http.StatusNotFound)
		return
	}
	credential := readCredential(c)
	if !h.allowMutation(c, credential.bearer) {
		return
	}
	var report clientSyncReport
	if !decodeRoomJSONLimit(c, &report, false, maxClientMetricBody) {
		return
	}
	if !report.valid() {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid sync metrics report")
		return
	}
	roomID, err := h.service.CheckClient(c.Request.Context(), c.Param("alias"), report.ClientID, credential.raw)
	if err != nil {
		roomError(c, err)
		return
	}
	if !h.service.AllowSyncMetrics(report.ClientID) {
		roomError(c, room.ErrRateLimited)
		return
	}
	for _, ms := range report.EchoMS {
		h.metrics.clientEcho.add(time.Duration(ms) * time.Millisecond)
	}
	if report.PendingAgeMS != nil {
		h.metrics.clientPending.add(time.Duration(*report.PendingAgeMS) * time.Millisecond)
	}
	if report.SSEFallback != 0 {
		h.metrics.clientFallback.Add(report.SSEFallback)
		requestLog(c).Named("sync").Info("client reported SSE fallback",
			zap.String("room_id", roomID), zap.String("client_id", report.ClientID))
	}
	h.metrics.clientStaleRetry.Add(report.StaleRetries)
	c.Status(http.StatusNoContent)
}
