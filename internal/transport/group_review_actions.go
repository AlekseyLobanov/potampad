package transport

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
)

type groupReviewActionRequest struct {
	GroupAction string               `json:"action"`
	RoomID      json.RawMessage      `json:"room_id"`
	DeltaMS     *int64               `json:"delta_ms"`
	BeginAt     storage.OptionalTime `json:"begin_at"`
	EndAt       storage.OptionalTime `json:"end_at"`
	DeadlineAt  *time.Time           `json:"deadline_at"`
	Enabled     *bool                `json:"enabled"`
}

func (h *adminHTTP) dispatchGroupReviewAction(c *gin.Context, scope storage.GroupReviewScope, repo *storage.Rooms) {
	var op storage.Operation
	var err error
	if c.Request.Method == http.MethodPost {
		var in groupReviewActionRequest
		if !decodeRoomJSONUnicode(c, &in, false, maxClassroomBody, true) {
			return
		}
		var roomID string
		if len(in.RoomID) != 0 {
			if err := json.Unmarshal(in.RoomID, &roomID); err != nil || roomID == "" {
				writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid room ID")
				return
			}
		}
		op, err = repo.StartGroupReviewAction(c.Request.Context(), scope, c.GetHeader("Idempotency-Key"), storage.GroupAction{
			Action: in.GroupAction, RoomID: roomID, DeltaMS: in.DeltaMS, BeginAt: in.BeginAt, EndAt: in.EndAt, DeadlineAt: in.DeadlineAt, Enabled: in.Enabled,
		})
	} else {
		limit, parseErr := strconv.Atoi(c.DefaultQuery("limit", "50"))
		if parseErr != nil || limit < 1 || limit > 100 {
			writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid page limit")
			return
		}
		op, err = repo.ReadGroupReviewOperation(c.Request.Context(), scope, c.Param("operation_id"), limit, c.Query("cursor"))
	}
	if err != nil {
		if !classroomError(c, err) {
			roomError(c, err)
		}
		return
	}
	if c.Request.Method == http.MethodPost {
		writeRoomJSON(c, http.StatusAccepted, gin.H{"operation_id": op.ID})
	} else {
		writeRoomJSON(c, http.StatusOK, op)
	}
}
