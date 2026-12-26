package transport

import (
	"errors"
	"net/http"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/storage"

	"github.com/gin-gonic/gin"
)

const (
	taskPreviewPath = "/api/v1/rooms/:alias/task-preview"
	taskBlocksPath  = "/api/v1/rooms/:alias/task-blocks"
)

type taskPreviewRequest struct {
	Grant   string `json:"grant"`
	Version string `json:"version,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

func (h *roomHTTP) taskPreview(c *gin.Context) {
	c.Header("Cache-Control", noStore)
	credential := readCredential(c)
	var req taskPreviewRequest
	if !h.allowMutation(c, credential.bearer) || !decodeRoomJSON(c, &req, false) {
		return
	}
	if !h.checkPreviewRate(c, req.Grant) {
		return
	}
	result, err := h.service.TaskPreview(c.Request.Context(), c.Param("alias"), credential.raw, req.Grant)
	if err != nil {
		h.previewError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *roomHTTP) taskPreviewFile(c *gin.Context) {
	c.Header("Cache-Control", noStore)
	credential := readCredential(c)
	var req taskPreviewRequest
	if !h.allowMutation(c, credential.bearer) || !decodeRoomJSON(c, &req, false) {
		return
	}
	if !h.checkPreviewRate(c, req.Grant) {
		return
	}
	info, body, err := h.service.TaskPreviewFile(c.Request.Context(), c.Param("alias"), credential.raw, req.Grant, c.Param("filename"), req.Version, req.SHA256)
	if err != nil {
		h.previewError(c, err)
		return
	}
	writeFile(c, info, body)
}

func (h *roomHTTP) reviewerTaskBlocks(c *gin.Context) {
	c.Header("Cache-Control", noStore)
	result, err := h.service.ReviewerTaskBlocks(c.Request.Context(), c.Param("alias"), readCredential(c).raw)
	if err != nil {
		h.previewError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *roomHTTP) previewError(c *gin.Context, err error) {
	if errors.Is(err, storage.ErrFileNotFound) {
		err = storage.ErrClassroomVersion
	}
	if errors.Is(err, access.ErrInvalidReviewer) {
		h.service.Limiter().Allow("reviewer", c.ClientIP(), time.Now())
	}
	if datasetError(c, err) || classroomError(c, err) {
		return
	}
	roomError(c, err)
}

func (h *roomHTTP) checkPreviewRate(c *gin.Context, grant string) bool {
	if grant == "" {
		return true
	}
	if decision := h.service.Limiter().Check("reviewer", c.ClientIP(), time.Now()); !decision.Allowed {
		roomError(c, decision.Err())
		return false
	}
	return true
}
