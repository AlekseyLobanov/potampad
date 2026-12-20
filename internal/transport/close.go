package transport

import (
	"net/http"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

func (h *roomHTTP) closeRoom(c *gin.Context) {
	actor, ok := h.editActor(c, true)
	if !ok {
		return
	}
	result, closed, err := h.service.Close(c.Request.Context(), actor)
	if err != nil {
		roomError(c, err)
		return
	}
	if closed {
		requestLog(c).Named("room").Info("room closed", zap.String("room_id", result.RoomID),
			zap.Int64("final_revision", result.FinalRevision), zap.Int64("final_event_seq", result.FinalEventSeq))
	}
	h.hub.Notify(actor.Alias)
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *roomHTTP) historyBoundary(c *gin.Context) {
	actor, ok := h.editActor(c, true)
	if !ok {
		return
	}
	var boundary storage.HistoryBoundary
	if !decodeRoomJSON(c, &boundary, false) {
		return
	}
	if err := h.service.HistoryBoundary(c.Request.Context(), actor, boundary); err != nil {
		roomError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *roomHTTP) reviewRequired(c *gin.Context) {
	account, ok := h.readAccount(c)
	if !ok {
		return
	}
	if !account.Session.Rights.CanReview {
		roomError(c, access.ErrReviewerRequired)
		return
	}
	notImplemented(c)
}
