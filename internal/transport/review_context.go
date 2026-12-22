package transport

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

func (h *roomHTTP) postReviewContext(c *gin.Context) {
	actor, ok := h.editActor(c, true)
	if !ok {
		return
	}
	var input history.ContextSignal
	if !decodeRoomJSON(c, &input, false) {
		return
	}
	snapshot := h.presence.Snapshot(actor.Alias, time.Now())
	if !slices.ContainsFunc(snapshot.Clients, func(entry presence.Entry) bool {
		return entry.Client.ClientID == input.ClientID
	}) {
		roomError(c, access.ErrClientForbidden)
		return
	}
	if err := h.service.RecordContext(c.Request.Context(), actor, input); err != nil {
		roomError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *roomHTTP) observeConnection(ctx context.Context, alias, clientID string, connected bool, at time.Time, logger *zap.Logger) {
	if err := h.service.ObserveRoomConnection(ctx, alias, clientID, connected, at); err != nil {
		logStreamFailure(logger, "record_room_connection", err)
	}
}
