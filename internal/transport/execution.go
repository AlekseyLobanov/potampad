package transport

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
)

const (
	maxJSONBytesPerOutputByte = 6
	executionCommandOverhead  = 4096
)

func (h *roomHTTP) executionActor(c *gin.Context) (collaboration.Actor, bool) {
	actor, ok := h.editActor(c, true)
	if ok {
		state, verified := h.readAccount(c)
		if !verified {
			return actor, false
		}
		terminal := strings.HasSuffix(c.FullPath(), "/finish") || strings.HasSuffix(c.FullPath(), "/stop")
		if decision := h.service.AllowExecution(state.Room.ID, state.Session.ParticipantID, terminal); !decision.Allowed {
			roomError(c, decision.Err())
			ok = false
		}
	}
	return actor, ok
}

func (h *roomHTTP) setExecution(c *gin.Context) {
	actor, ok := h.executionActor(c)
	if !ok {
		return
	}
	var payload struct {
		storage.Command
		Enabled *bool `json:"enabled"`
	}
	if !decodeRoomJSON(c, &payload, false) {
		return
	}
	if payload.Enabled == nil {
		roomError(c, collaboration.ErrInvalidRequest)
		return
	}
	req := storage.SetExecutionRequest{Command: payload.Command, Enabled: *payload.Enabled}
	reply, err := h.service.SetExecution(c.Request.Context(), actor, req)
	h.executionResponse(c, actor, reply, err)
}

func (h *roomHTTP) startRun(c *gin.Context) {
	actor, ok := h.executionActor(c)
	if !ok {
		return
	}
	var req storage.StartRunRequest
	if !decodeRoomJSON(c, &req, false) {
		return
	}
	reply, err := h.service.StartRun(c.Request.Context(), actor, req)
	h.executionResponse(c, actor, reply, err)
}

func (h *roomHTTP) finishRun(c *gin.Context) {
	actor, ok := h.executionActor(c)
	if !ok {
		return
	}
	state, ok := h.readAccount(c)
	if !ok {
		return
	}
	if state.Policy.CodeExecution == nil {
		roomError(c, storage.ErrExecutionForbidden)
		return
	}
	var req storage.FinishRunRequest
	maxBytes := int64(state.Policy.CodeExecution.MaxOutputBytes)
	limit := min(maxBytes, (math.MaxInt64-executionCommandOverhead)/maxJSONBytesPerOutputByte)
	if !decodeRoomJSONLimit(c, &req, false, limit*maxJSONBytesPerOutputByte+executionCommandOverhead) {
		return
	}
	reply, err := h.service.FinishRun(c.Request.Context(), actor, c.Param("id"), req)
	h.executionResponse(c, actor, reply, err)
}

func (h *roomHTTP) stopRun(c *gin.Context) {
	actor, ok := h.executionActor(c)
	if !ok {
		return
	}
	var req storage.StopRunRequest
	if !decodeRoomJSON(c, &req, false) {
		return
	}
	reply, err := h.service.StopRun(c.Request.Context(), actor, c.Param("id"), req)
	h.executionResponse(c, actor, reply, err)
}

func (h *roomHTTP) executionResponse(c *gin.Context, actor collaboration.Actor, reply any, err error) {
	if err != nil {
		if rate, ok := errors.AsType[storage.ExecutionRateError](err); ok {
			c.Header("Retry-After", strconv.FormatInt(int64((rate.RetryAfter-1)/time.Second)+1, 10))
		}
		roomError(c, err)
		return
	}
	h.hub.Notify(actor.Alias)
	writeRoomJSON(c, http.StatusOK, reply)
}
