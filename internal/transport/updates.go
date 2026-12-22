package transport

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/gin-gonic/gin"
)

const defaultSyncPage = 50

func (h *roomHTTP) editActor(c *gin.Context, mutation bool) (collaboration.Actor, bool) {
	credential := readCredential(c)
	if mutation && !h.allowMutation(c, credential.bearer) {
		return collaboration.Actor{}, false
	}
	if credential.raw == "" {
		roomError(c, access.ErrSessionRequired)
		return collaboration.Actor{}, false
	}
	return collaboration.Actor{Alias: c.Param("alias"), Token: access.Hash(credential.raw)}, true
}

func (h *roomHTTP) push(c *gin.Context) {
	if h.metrics != nil {
		if !h.pushBatch(c) {
			h.metrics.rejectBatch(transportHTTP, c.GetString(apiErrorCodeKey))
		}
		return
	}
	h.pushBatch(c)
}

// pushBatch reports whether the request reached the collaboration service.
func (h *roomHTTP) pushBatch(c *gin.Context) bool {
	actor, ok := h.editActor(c, true)
	if !ok {
		return false
	}
	names := h.presenceNames.forRoom(actor.Alias)
	nameEpoch := names.epoch.Load()
	state, ok := h.readAccount(c)
	if !ok {
		return false
	}
	var req collaboration.BatchRequest
	if !decodeRoomJSONLimit(c, &req, false, int64(state.Policy.Sync.MaxBatchBytes)) {
		return false
	}
	// The first HTTP edit can create presence when it commits. Order that
	// registration with rename without holding the lock during body reads.
	started := time.Now()
	names.Lock()
	if names.epoch.Load() != nameEpoch {
		state, ok = h.readAccount(c)
		if !ok {
			names.Unlock()
			return false
		}
	}
	result, err := h.service.Edits().PushBatchResult(c.Request.Context(), actor, req, h.admitEdit(state, req.ClientID, presence.Handle{}))
	names.Unlock()
	h.metrics.batch(transportHTTP, started, result, err)
	if err != nil {
		roomError(c, err)
		return true
	}
	h.hub.Notify(actor.Alias)
	writeRoomJSON(c, http.StatusOK, result.Receipt)
	return true
}

func (h *roomHTTP) receipt(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	result, err := h.service.Edits().Receipt(c.Request.Context(), actor, c.Param("client_id"), c.Param("batch_id"))
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *roomHTTP) sync(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	after, err := strconv.ParseInt(c.Query("after_event_seq"), 10, 64)
	if err != nil {
		roomError(c, collaboration.ErrInvalidCursor)
		return
	}
	limit := defaultSyncPage
	if value, present := c.GetQuery("limit"); present {
		limit, err = strconv.Atoi(value)
		if err != nil {
			roomError(c, collaboration.ErrInvalidCursor)
			return
		}
	}
	started := time.Now()
	page, err := h.service.Edits().Sync(c.Request.Context(), actor, c.Query("client_id"), after, limit)
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, page)
	if page.TrackConnection && !page.HasMore {
		now := time.Now()
		clientID := c.Query("client_id")
		snapshot := h.presence.Snapshot(actor.Alias, now)
		for _, peer := range snapshot.Clients {
			if peer.Client.ClientID == clientID {
				h.observeConnection(c.Request.Context(), actor.Alias, clientID, true, now, requestLog(c))
				break
			}
		}
	}
	if h.metrics != nil && len(page.Events) != 0 {
		h.metrics.httpReplay.observe(started)
	}
}

func (h *roomHTTP) document(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	doc, err := h.service.Edits().Document(c.Request.Context(), actor)
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, doc)
}

func (h *roomHTTP) language(c *gin.Context) {
	actor, ok := h.editActor(c, true)
	if !ok {
		return
	}
	var req struct {
		Language         string `json:"language"`
		ExpectedEventSeq *int64 `json:"expected_event_seq"`
	}
	if !decodeRoomJSON(c, &req, false) {
		return
	}
	if req.ExpectedEventSeq == nil {
		roomError(c, collaboration.ErrInvalidMetadata)
		return
	}
	doc, err := h.service.Edits().SetLanguage(c.Request.Context(), actor, req.Language, *req.ExpectedEventSeq)
	if err != nil {
		roomError(c, err)
		return
	}
	h.hub.Notify(actor.Alias)
	writeRoomJSON(c, http.StatusOK, doc)
}

func (h *roomHTTP) rename(c *gin.Context) {
	actor, ok := h.editActor(c, true)
	if !ok {
		return
	}
	var req struct {
		DisplayName string `json:"display_name"`
	}
	if !decodeRoomJSON(c, &req, false) {
		return
	}
	names := h.presenceNames.forRoom(actor.Alias)
	names.Lock()
	result, err := h.service.Edits().Rename(c.Request.Context(), actor, req.DisplayName)
	if err == nil {
		h.presence.Rename(actor.Alias, result.ParticipantID, result.DisplayName, result.EventSeq)
		names.epoch.Add(1)
	}
	names.Unlock()
	if err != nil {
		roomError(c, err)
		return
	}
	h.hub.Notify(actor.Alias)
	writeRoomJSON(c, http.StatusOK, result)
}

func editError(err error) (string, int) {
	switch {
	case errors.Is(err, collaboration.ErrInvalidChanges):
		return "invalid_changeset", http.StatusBadRequest
	case errors.Is(err, collaboration.ErrInvalidRequest), errors.Is(err, collaboration.ErrInvalidMetadata):
		return invalidRequestCode, http.StatusBadRequest
	case errors.Is(err, collaboration.ErrStaleRevision):
		return "stale_revision", http.StatusConflict
	case errors.Is(err, collaboration.ErrIdempotencyConflict):
		return "idempotency_conflict", http.StatusConflict
	case errors.Is(err, collaboration.ErrUpgradeRequired):
		return "client_upgrade_required", http.StatusConflict
	case errors.Is(err, collaboration.ErrStateConflict):
		return "state_conflict", http.StatusConflict
	case errors.Is(err, collaboration.ErrMissingBatch):
		return "batch_not_found", http.StatusNotFound
	case errors.Is(err, collaboration.ErrBeforeJoin):
		return "sync_before_join", http.StatusForbidden
	case errors.Is(err, collaboration.ErrInvalidCursor):
		return "invalid_cursor", http.StatusBadRequest
	case errors.Is(err, collaboration.ErrBatchTooLarge):
		return "batch_too_large", http.StatusRequestEntityTooLarge
	case errors.Is(err, collaboration.ErrDocumentTooLarge):
		return "document_too_large", http.StatusRequestEntityTooLarge
	default:
		return "", 0
	}
}
