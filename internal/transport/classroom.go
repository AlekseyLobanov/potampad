package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
)

const (
	classroomNextCursor          = "next_cursor"
	maxClassroomBody             = 2 << 20
	classroomItems               = "items"
	classroomIdempotencyConflict = "idempotency_conflict"
	managementGroupsPath         = managementPath + "/groups"
	managementRoomsPath          = managementPath + "/rooms"
	reviewerMetadataPath         = "/api/v1/rooms/:alias/metadata"
)

func (h *managementHTTP) classroomHandlers() map[route]gin.HandlerFunc {
	return map[route]gin.HandlerFunc{
		{http.MethodPost, managementGroupsPath + "/:id/actions"}:           h.startGroupAction,
		{http.MethodGet, managementPath + "/operations/:id"}:               h.readOperation,
		{http.MethodGet, managementGroupsPath + "/:id/files"}:              h.listFiles,
		{http.MethodPut, managementGroupsPath + "/:id/files/:filename"}:    h.putFile,
		{http.MethodGet, managementGroupsPath + "/:id/files/:filename"}:    h.getFile,
		{http.MethodDelete, managementGroupsPath + "/:id/files/:filename"}: h.deleteFile,
		{http.MethodGet, managementRoomsPath + "/:id/files"}:               h.listFiles,
		{http.MethodPut, managementRoomsPath + "/:id/files/:filename"}:     h.putFile,
		{http.MethodGet, managementRoomsPath + "/:id/files/:filename"}:     h.getFile,
		{http.MethodDelete, managementRoomsPath + "/:id/files/:filename"}:  h.deleteFile,

		{http.MethodDelete, managementRoomsPath + "/:id"}:                  h.deleteManagedRoom,
		{http.MethodPost, managementRoomsPath + "/:id/close"}:              h.closeManagedRoom,
		{http.MethodGet, managementAdmissionsPath}:                         h.listAdmissions,
		{http.MethodDelete, managementAdmissionsPath + "/:participant_id"}: h.revokeAdmission,
		{http.MethodGet, managementGroupsPath}:                             h.listClassroomGroups,
		{http.MethodPost, managementGroupsPath}:                            h.createClassroomGroup,
		{http.MethodGet, managementGroupsPath + "/:id"}:                    h.getClassroomGroup,
		{http.MethodDelete, managementGroupsPath + "/:id"}:                 h.deleteManagedGroup,
		{http.MethodPatch, managementGroupsPath + "/:id"}:                  h.patchClassroomGroup,
		{http.MethodGet, managementGroupsPath + "/:id/rooms"}:              h.listClassroomRooms,
		{http.MethodGet, managementGroupsPath + "/:id/summary"}:            h.classroomSummary,
		{http.MethodGet, managementRoomsPath}:                              h.listClassroomRooms,
		{http.MethodPost, managementRoomsPath}:                             h.createClassroomRoom,
		{http.MethodGet, managementRoomsPath + "/:id"}:                     h.getClassroomRoom,
		{http.MethodPatch, managementRoomsPath + "/:id"}:                   h.patchClassroomRoom,
	}
}

func classroomIdentity(c *gin.Context) (context.Context, storage.Principal) {
	principal, raw := managementIdentity(c.Request.Context())
	return storage.WithManagementCredential(c.Request.Context(), raw), principal
}

func (h *managementHTTP) createClassroomGroup(c *gin.Context) {
	var in storage.GroupInput
	if !decodeRoomJSONUnicode(c, &in, false, maxClassroomBody, true) {
		return
	}
	ctx, actor := classroomIdentity(c)
	result, err := h.admin.CreateRoomGroup(ctx, actor, c.GetHeader("Idempotency-Key"), in)
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusCreated, result)
}

func (h *managementHTTP) createClassroomRoom(c *gin.Context) {
	var raw json.RawMessage
	if !decodeRoomJSONUnicode(c, &raw, false, maxClassroomBody, true) {
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid request fields")
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
	for _, key := range []string{"alias", "display_name", "session_mode"} {
		if _, ok := fields[key]; ok {
			h.createRoomGlobal(c)
			return
		}
	}
	var in storage.ManagedRoomInput
	if !decodeRoomJSONUnicode(c, &in, false, maxClassroomBody, true) {
		return
	}
	ctx, actor := classroomIdentity(c)
	result, err := h.admin.CreateManagedRoom(ctx, actor, c.GetHeader("Idempotency-Key"), in)
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusCreated, result)
}

func (h *managementHTTP) getClassroomGroup(c *gin.Context) {
	result, err := h.admin.GetRoomGroup(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *managementHTTP) getClassroomRoom(c *gin.Context) {
	result, err := h.admin.GetManagedRoom(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *managementHTTP) patchClassroomGroup(c *gin.Context) {
	var request groupMetadataRequest
	if !decodeRoomJSONUnicode(c, &request, false, maxClassroomBody, true) || !request.valid(c) {
		return
	}
	in := storage.GroupPatch{MetadataPatch: request.patch(), ExpiresAt: request.ExpiresAt}
	ctx, actor := classroomIdentity(c)
	result, err := h.admin.PatchRoomGroup(ctx, actor, c.Param("id"), in)
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *managementHTTP) patchClassroomRoom(c *gin.Context) {
	var request managedTemporalRequest
	if !decodeRoomJSONUnicode(c, &request, false, maxClassroomBody, true) || !request.valid(c) {
		return
	}
	ctx, actor := classroomIdentity(c)
	result, err := h.admin.PatchManagedRoom(ctx, actor, c.Param("id"), storage.ManagedRoomPatch{MetadataPatch: request.patch(), BeginAt: request.BeginAt, EndAt: request.EndAt, TimeLimitMS: request.TimeLimitMS})
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func classroomPage(c *gin.Context) (storage.ClassroomPage, bool) {
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil || limit < 1 || limit > 100 {
		writeAPIError(c, http.StatusBadRequest, "invalid_request", "Invalid page limit")
		return storage.ClassroomPage{}, false
	}
	return storage.ClassroomPage{Limit: limit + 1, Cursor: c.Query("cursor"), GroupID: c.Param("id"), Status: c.Query("status"), Alias: c.Query("alias"), Sort: c.Query("sort"), Direction: c.Query("direction")}, true
}

func (h *managementHTTP) listClassroomGroups(c *gin.Context) {
	page, ok := classroomPage(c)
	if !ok {
		return
	}
	groups, err := h.admin.ListRoomGroups(c.Request.Context(), page)
	if err != nil {
		h.classroomError(c, err)
		return
	}
	var next *string
	if len(groups) == page.Limit {
		last := groups[len(groups)-2]
		cursor := storage.ClassroomCursor(last.CreatedAt, last.ID)
		next = &cursor
		groups = groups[:len(groups)-1]
	}
	writeRoomJSON(c, http.StatusOK, gin.H{classroomItems: groups, classroomNextCursor: next})
}

func (h *managementHTTP) listClassroomRooms(c *gin.Context) {
	page, ok := classroomPage(c)
	if !ok {
		return
	}
	if page.GroupID == "" {
		page.GroupID = c.Query("group_id")
	}
	rooms, err := h.admin.ListManagedRooms(c.Request.Context(), page)
	if err != nil {
		h.classroomError(c, err)
		return
	}
	var next *string
	if len(rooms) == page.Limit {
		last := rooms[len(rooms)-2]
		cursor := storage.ManagedRoomCursor(page, last)
		next = &cursor
		rooms = rooms[:len(rooms)-1]
	}
	writeRoomJSON(c, http.StatusOK, gin.H{classroomItems: rooms, classroomNextCursor: next})
}

func (h *managementHTTP) classroomSummary(c *gin.Context) {
	result, err := h.admin.RoomGroupSummary(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *managementHTTP) classroomError(c *gin.Context, err error) {
	if datasetError(c, err) {
		return
	}
	if classroomError(c, err) {
		return
	}
	h.managementError(c, err)
}

func classroomError(c *gin.Context, err error) bool {
	var code string
	status := http.StatusConflict
	switch {
	case errors.Is(err, storage.ErrIdempotencyConflict):
		code = classroomIdempotencyConflict
	case errors.Is(err, storage.ErrOperationNotFound):
		code = "operation_not_found"
		status = http.StatusNotFound
	case errors.Is(err, storage.ErrBeginLocked):
		code = "invalid_request"
	case errors.Is(err, storage.ErrDeadlineInPast):
		code = "deadline_in_past"
	case errors.Is(err, storage.ErrClassroomVersion):
		code = "version_conflict"
	case errors.Is(err, storage.ErrRuntimeUnavailable):
		code = "runtime_unavailable"
	case errors.Is(err, storage.ErrGroupNotFound):
		code = "group_not_found"
		status = http.StatusNotFound
	default:
		return false
	}
	writeAPIError(c, status, code, http.StatusText(status))
	return true
}

func (h *roomHTTP) getReviewerMetadata(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	result, err := h.service.ReviewerMetadata(c.Request.Context(), actor)
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *roomHTTP) patchReviewerMetadata(c *gin.Context) {
	actor, ok := h.editActor(c, true)
	if !ok {
		return
	}
	var request metadataRequest
	if !decodeRoomJSONUnicode(c, &request, false, maxClassroomBody, true) || !request.valid(c) {
		return
	}
	result, err := h.service.PatchReviewerMetadata(c.Request.Context(), actor, request.patch())
	if err != nil {
		if !classroomError(c, err) {
			roomError(c, err)
		}
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

type metadataRequest struct {
	ExpectedVersion *int64  `json:"expected_version"`
	Title           *string `json:"title"`
	Notes           *string `json:"notes"`
}

type groupMetadataRequest struct {
	metadataRequest
	ExpiresAt storage.OptionalTime `json:"expires_at"`
}

func (request metadataRequest) valid(c *gin.Context) bool {
	if request.ExpectedVersion == nil {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "expected_version is required")
		return false
	}
	return true
}

func (request metadataRequest) patch() storage.MetadataPatch {
	return storage.MetadataPatch{ExpectedVersion: *request.ExpectedVersion, Title: request.Title, Notes: request.Notes}
}

// JSON's decoder replaces unpaired surrogate escapes. Reject them before
// decoding to keep accepted text identical to the caller's Unicode input.
func validJSONSurrogates(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		value, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		switch {
		case value >= 0xDC00 && value <= 0xDFFF:
			return false
		case value >= 0xD800 && value <= 0xDBFF:
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			low, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if low < 0xDC00 || low > 0xDFFF {
				return false
			}
			i += 6
		}
	}
	return true
}

func (h *managementHTTP) closeManagedRoom(c *gin.Context) {
	ctx, actor := classroomIdentity(c)
	result, _, err := h.admin.CloseManagedRoom(ctx, actor, c.Param("id"))
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

type managedTemporalRequest struct {
	metadataRequest
	BeginAt     storage.OptionalTime  `json:"begin_at"`
	EndAt       storage.OptionalTime  `json:"end_at"`
	TimeLimitMS storage.OptionalInt64 `json:"time_limit_ms"`
}

func (h *managementHTTP) deleteManagedRoom(c *gin.Context) {
	id := c.Param("id")
	if !validBrowserID(id) {
		writeAPIError(c, http.StatusNotFound, "resource_not_found", "Resource not found")
		return
	}
	ctx, actor := classroomIdentity(c)
	alias, err := h.admin.DeleteManagedRoom(ctx, actor, id)
	if err != nil {
		h.classroomError(c, err)
		return
	}
	if alias != "" {
		h.hub.Notify(alias)
	}
	c.Status(http.StatusNoContent)
}

func (h *managementHTTP) deleteManagedGroup(c *gin.Context) {
	if !validBrowserID(c.Param("id")) {
		writeAPIError(c, http.StatusNotFound, "resource_not_found", "Resource not found")
		return
	}
	var in storage.DeleteGroupInput
	if !decodeRoomJSONUnicode(c, &in, false, maxClassroomBody, true) {
		return
	}
	ctx, actor := classroomIdentity(c)
	if err := h.admin.DeleteManagedGroup(ctx, actor, c.Param("id"), c.GetHeader("Idempotency-Key"), in); err != nil {
		h.classroomError(c, err)
		return
	}
	c.Status(http.StatusAccepted)
}
