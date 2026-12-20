package transport

import (
	"errors"
	"net/http"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
)

func presenceRules(state storage.RoomAccess) presence.Policy {
	return presence.Policy{
		MaxParticipants: state.Policy.MaxParticipants, MaxSelections: state.Policy.MaxSelectionsPerClient,
		MaxDocumentBytes: state.Policy.MaxDocumentBytes, TTL: state.Policy.Presence.TTL,
		UpdateInterval: state.Policy.Presence.UpdateInterval,
	}
}

func (h *roomHTTP) readPresence(c *gin.Context) {
	state, ok := h.readAccount(c)
	if !ok {
		return
	}
	now := time.Now()
	h.sweepPresence(state.Room.Alias, now)
	writeRoomJSON(c, http.StatusOK, h.presence.Snapshot(state.Room.Alias, now))
}

func (h *roomHTTP) postPresence(c *gin.Context) {
	credential := readCredential(c)
	if !h.allowMutation(c, credential.bearer) {
		return
	}
	state, ok := h.readAccount(c)
	if !ok {
		return
	}
	if !state.Session.Rights.CanEdit {
		roomError(c, access.ErrRoomClosed)
		return
	}
	var update presence.Update
	if !decodeRoomJSON(c, &update, false) {
		return
	}
	if _, err := h.service.CheckClient(c.Request.Context(), state.Room.Alias, update.ClientID, credential.raw); err != nil {
		roomError(c, err)
		return
	}
	now := time.Now()
	h.sweepPresence(state.Room.Alias, now)
	notice, err := h.presence.UpdateHTTP(state.Room.Alias, update, state.Document.Revision, state.Document.Text, now)
	if err != nil {
		presenceError(c, err)
		return
	}
	if notice.Type != "" {
		h.hub.Publish(state.Room.Alias, notice)
	}
	c.Status(http.StatusNoContent)
}

func (h *roomHTTP) sweepPresence(alias string, now time.Time) {
	for _, notice := range h.presence.Sweep(alias, now) {
		h.hub.Publish(alias, notice)
	}
}

func presenceError(c *gin.Context, err error) {
	status, code, message := presenceOutcome(err)
	writeAPIError(c, status, code, message)
}

func presenceOutcome(err error) (int, string, string) {
	switch {
	case errors.Is(err, presence.ErrFull):
		return http.StatusTooManyRequests, "room_full", "Room participant limit reached"
	case errors.Is(err, presence.ErrInvalid):
		return http.StatusBadRequest, "invalid_cursor", "Invalid presence coordinates"
	default:
		return http.StatusConflict, "stale_connection", "Presence requires the current connection"
	}
}
