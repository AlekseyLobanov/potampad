package transport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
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
	h.sweepPresence(c.Request.Context(), state.Room.Alias, now, requestLog(c))
	unlock := h.presenceNames.lock(state.Room.Alias)
	snapshot := h.presence.Snapshot(state.Room.Alias, time.Now())
	unlock()
	writeRoomJSON(c, http.StatusOK, snapshot)
}

func (h *roomHTTP) editablePresence(c *gin.Context) (storage.RoomAccess, bool) {
	state, ok := h.readAccount(c)
	if !ok {
		return storage.RoomAccess{}, false
	}
	if state.Room.Status != access.OpenStatus {
		roomError(c, access.ErrRoomClosed)
		return storage.RoomAccess{}, false
	}
	if !state.Session.Rights.CanEdit {
		roomError(c, access.ErrClientForbidden)
		return storage.RoomAccess{}, false
	}
	return state, true
}

func (h *roomHTTP) verifyPresenceClient(c *gin.Context, state storage.RoomAccess, clientID, token string) bool {
	if _, err := h.service.CheckClient(c.Request.Context(), state.Room.Alias, strings.ToLower(clientID), token); err != nil {
		roomError(c, err)
		return false
	}
	return true
}

func (h *roomHTTP) registerPollingPresence(c *gin.Context) {
	actor := readCredential(c)
	if !h.allowMutation(c, actor.bearer) {
		return
	}
	var body struct {
		ClientID string `json:"client_id"`
	}
	if !decodeRoomJSON(c, &body, false) {
		return
	}
	unlock := h.presenceNames.lock(c.Param("alias"))
	state, ok := h.editablePresence(c)
	if !ok || !h.verifyPresenceClient(c, state, body.ClientID, actor.raw) {
		unlock()
		return
	}
	now := time.Now()
	id, notices, err := h.presence.RegisterPolling(presenceIdentity(state, body.ClientID), presenceRules(state), now)
	unlock()
	for _, notice := range notices {
		h.publishPresenceObservation(c.Request.Context(), state.Room.Alias, notice, now, requestLog(c))
	}
	if err != nil {
		presenceError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, gin.H{"polling_id": id})
}

func presenceIdentity(state storage.RoomAccess, clientID string) presence.Identity {
	return presence.Identity{
		Room: state.Room.Alias, ClientID: clientID, ParticipantID: state.Session.ParticipantID,
		DisplayName: state.Session.DisplayName, Revision: state.Document.Revision, EventSeq: state.Document.EventSeq,
	}
}

func (h *roomHTTP) postPresence(c *gin.Context) {
	actor := readCredential(c)
	if !h.allowMutation(c, actor.bearer) {
		return
	}
	var body struct {
		presence.Update
		PollingID json.RawMessage `json:"polling_id"`
		Sequence  *int64          `json:"presence_seq"`
	}
	if !decodeRoomJSON(c, &body, false) {
		return
	}
	state, ok := h.editablePresence(c)
	if !ok || !h.verifyPresenceClient(c, state, body.ClientID, actor.raw) {
		return
	}
	var id string
	if body.PollingID != nil && (json.Unmarshal(body.PollingID, &id) != nil || id == "") {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid polling_id")
		return
	}
	if id != "" && (body.Sequence == nil || body.Selections == nil) {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Polling requires presence_seq and a selections array")
		return
	}
	if body.Sequence != nil {
		body.Update.Sequence = *body.Sequence
	}
	now := time.Now()
	h.sweepPresence(c.Request.Context(), state.Room.Alias, now, requestLog(c))
	var notice presence.Notice
	var err error
	if id != "" {
		notice, err = h.presence.UpdatePolling(state.Room.Alias, id, body.Update, state.Document.Revision, state.Document.Text, now)
	} else {
		notice, err = h.presence.UpdateHTTP(state.Room.Alias, body.Update, state.Document.Revision, state.Document.Text, now)
	}
	if err != nil {
		presenceError(c, err)
		return
	}
	if notice.Type != "" {
		h.hub.Publish(state.Room.Alias, notice)
	}
	c.Status(http.StatusNoContent)
}

func (h *roomHTTP) sweepPresence(ctx context.Context, alias string, now time.Time, logger *zap.Logger) {
	for _, notice := range h.presence.Sweep(alias, now) {
		h.publishPresenceObservation(ctx, alias, notice, now, logger)
	}
}

func (h *roomHTTP) publishPresenceObservation(ctx context.Context, alias string, notice presence.Notice, now time.Time, logger *zap.Logger) {
	h.hub.Publish(alias, notice)
	if notice.Type == "presence.left" {
		if ids, ok := notice.Payload.(map[string]string); ok {
			h.observeConnection(ctx, alias, ids["client_id"], false, now, logger)
		}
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
