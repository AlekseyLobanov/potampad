package transport

import (
	"net/http"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/gin-gonic/gin"
)

func (h *roomHTTP) exportHistory(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	if h.metrics != nil {
		started := time.Now()
		defer h.metrics.export.observe(started)
	}
	cut, err := h.service.ReadExport(c.Request.Context(), actor)
	if err != nil {
		roomError(c, err)
		return
	}
	c.Header("Content-Type", "application/json")
	c.Header("Cache-Control", noStore)
	c.Header("Content-Disposition", "attachment; filename=potampad-history.json")
	c.Status(http.StatusOK)
	if err := export.Write(c.Request.Context(), c.Writer, cut); err != nil {
		_ = c.Error(err)
	}
}
