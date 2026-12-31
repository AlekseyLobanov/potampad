package transport

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

func (h *roomHTTP) exportHistory(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	if !h.requireProof(c, exportAction, c.Param("alias")) {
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
	h.writeHistoryExport(c, cut)
}

func (h *roomHTTP) writeHistoryExport(c *gin.Context, cut export.Cut) {
	c.Header("Content-Type", "application/json")
	c.Header("Cache-Control", noStore)
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", export.HistoryFilename(cut)))
	c.Header("X-PotamPad-History-Version", strconv.Itoa(export.FormatVersion))
	c.Header("X-PotamPad-History-Format", "potampad-history")
	c.Header("X-PotamPad-History-Position-Encoding", "utf-16")
	c.Header("X-PotamPad-History-Line-Ending", "LF")
	c.Header("X-Content-Type-Options", "nosniff")
	logger := requestLog(c).Named(exportAction).With(zap.String("room_id", cut.RoomID))
	logger.Info("history export started", zap.Int64("revision", cut.Boundary.Revision), zap.Int64("event_seq", cut.Boundary.EventSeq))
	c.Status(http.StatusOK)
	if err := export.Write(c.Request.Context(), c.Writer, cut, h.signer); err != nil {
		logStreamIOFailure(logger, "write", err)
	}
}
