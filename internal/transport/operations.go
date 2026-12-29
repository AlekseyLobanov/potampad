package transport

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"

	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
)

type groupActionRequest struct {
	Action  string               `json:"action"`
	DeltaMS *int64               `json:"delta_ms"`
	BeginAt storage.OptionalTime `json:"begin_at"`
	EndAt   storage.OptionalTime `json:"end_at"`
}

func (h *managementHTTP) startGroupAction(c *gin.Context) {
	var in groupActionRequest
	if !decodeRoomJSONUnicode(c, &in, false, maxClassroomBody, true) {
		return
	}
	ctx, p := classroomIdentity(c)
	op, err := h.admin.StartGroupAction(ctx, p, c.Param("id"), c.GetHeader("Idempotency-Key"), storage.GroupAction{Action: in.Action, DeltaMS: in.DeltaMS, BeginAt: in.BeginAt, EndAt: in.EndAt})
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusAccepted, gin.H{"operation_id": op.ID})
}

func (h *managementHTTP) readOperation(c *gin.Context) {
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil || limit < 1 || limit > 100 {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid page limit")
		return
	}
	op, err := h.admin.ReadOperation(c.Request.Context(), c.Param("id"), limit, c.Query("cursor"))
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, op)
}

func (r *managedTemporalRequest) UnmarshalJSON(raw []byte) error {
	type request managedTemporalRequest
	return decodeTemporalPatch(raw, (*request)(r))
}

func decodeTemporalPatch(raw []byte, target any) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("decode managed temporal patch: %w", err)
	}
	for _, key := range []string{"title", "notes"} {
		if value, ok := fields[key]; ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("%s cannot be null: %w", key, collaboration.ErrInvalidRequest)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode managed temporal patch: %w", err)
	}
	return nil
}

func (r managedTemporalRequest) valid(c *gin.Context) bool {
	if !r.metadataRequest.valid(c) {
		return false
	}
	if *r.ExpectedVersion < 0 || (r.Title == nil && r.Notes == nil && !r.BeginAt.Set && !r.EndAt.Set && !r.TimeLimitMS.Set) {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid patch")
		return false
	}
	return true
}
