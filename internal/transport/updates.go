package transport

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"example.com/potampad/backend/internal/access"
	"example.com/potampad/backend/internal/collaboration"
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
	actor, ok := h.editActor(c, true)
	if !ok {
		return
	}
	state, ok := h.readAccount(c)
	if !ok {
		return
	}
	var req collaboration.BatchRequest
	if !decodeRoomJSONLimit(c, &req, false, int64(state.Policy.Sync.MaxBatchBytes)) {
		return
	}
	started := time.Now()
	receipt, err := h.service.Edits().PushBatch(c.Request.Context(), actor, req)
	h.metrics.batch("http", started, err)
	if err != nil {
		roomError(c, err)
		return
	}
	h.hub.Notify(actor.Alias)
	writeRoomJSON(c, http.StatusOK, receipt)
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
	page, err := h.service.Edits().Sync(c.Request.Context(), actor, c.Query("client_id"), after, limit)
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, page)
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
	result, err := h.service.Edits().Rename(c.Request.Context(), actor, req.DisplayName)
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
		return "invalid_request", http.StatusBadRequest
	case errors.Is(err, collaboration.ErrStaleRevision):
		return "stale_revision", http.StatusConflict
	case errors.Is(err, collaboration.ErrIdempotencyConflict):
		return "idempotency_conflict", http.StatusConflict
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
