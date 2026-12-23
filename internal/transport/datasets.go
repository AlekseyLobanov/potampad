package transport

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
)

const (
	roomFilesPath            = "/api/v1/rooms/:alias/files"
	executionPreparationPath = "/api/v1/rooms/:alias/execution/preparation"
)

func datasetError(c *gin.Context, err error) bool {
	status := http.StatusConflict
	var code string
	switch {
	case errors.Is(err, storage.ErrFileNotFound):
		status, code = http.StatusNotFound, "file_not_found"
	case errors.Is(err, storage.ErrFileVersion):
		status, code = http.StatusPreconditionFailed, "version_conflict"
	case errors.Is(err, storage.ErrFileNameConflict):
		code = "file_name_conflict"
	case errors.Is(err, storage.ErrFileLimit):
		code = "file_limit_exceeded"
	case errors.Is(err, storage.ErrFileTooLarge):
		status, code = http.StatusRequestEntityTooLarge, "file_too_large"
	case errors.Is(err, storage.ErrFilesFrozen):
		code = "files_frozen"
	case errors.Is(err, storage.ErrRuntimeUnavailable):
		code = "runtime_unavailable"
	case errors.Is(err, storage.ErrLanguageLocked):
		code = "language_locked"
	default:
		return false
	}
	c.Header("Cache-Control", noStore)
	writeAPIError(c, status, code, http.StatusText(status))
	return true
}

func quotedVersion(c *gin.Context) (string, bool) {
	raw := c.GetHeader("If-Match")
	if raw == "" {
		return "", true
	}
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' || strings.ContainsAny(raw[1:len(raw)-1], "\"\\\r\n") {
		roomError(c, collaboration.ErrInvalidRequest)
		return "", false
	}
	return raw[1 : len(raw)-1], true
}

func writeFile(c *gin.Context, info storage.RoomFileInfo, body []byte) {
	if acceptsGzip(c.GetHeader("Accept-Encoding")) {
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		if _, err := writer.Write(body); err != nil {
			roomError(c, fmt.Errorf("encode private file response: %w", err))
			return
		}
		if err := writer.Close(); err != nil {
			roomError(c, fmt.Errorf("finish private file response: %w", err))
			return
		}
		body = compressed.Bytes()
		c.Header("Content-Encoding", "gzip")
	}
	c.Header("Content-Length", strconv.Itoa(len(body)))
	c.Header("Cache-Control", "private, no-store")
	c.Header("Vary", "Accept-Encoding")
	c.Header("ETag", strconv.Quote(info.Version))
	c.Data(http.StatusOK, "application/octet-stream", body)
}

func (h *managementHTTP) fileOwner(c *gin.Context) storage.FileOwner {
	_, principal := classroomIdentity(c)
	scope := "room"
	if strings.HasPrefix(c.FullPath(), managementGroupsPath+"/") {
		scope = "group"
	}
	return storage.FileOwner{Scope: scope, ID: c.Param("id"), Principal: principal}
}

func (h *managementHTTP) listFiles(c *gin.Context) {
	ctx, _ := classroomIdentity(c)
	items, err := h.admin.ListFiles(ctx, h.fileOwner(c))
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, gin.H{classroomItems: items})
}

func (h *managementHTTP) putFile(c *gin.Context) {
	if c.GetHeader("Content-Encoding") != "" {
		roomError(c, collaboration.ErrInvalidRequest)
		return
	}
	media, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || media != "application/octet-stream" {
		writeAPIError(c, http.StatusUnsupportedMediaType, "unsupported_media_type", http.StatusText(http.StatusUnsupportedMediaType))
		return
	}
	version, ok := quotedVersion(c)
	if !ok {
		return
	}
	ctx, _ := classroomIdentity(c)
	owner := h.fileOwner(c)
	info, err := h.admin.PutFile(ctx, owner, c.Param("filename"), c.Request.Body, version)
	if err != nil {
		h.classroomError(c, err)
		return
	}
	status := http.StatusOK
	if info.Created {
		status = http.StatusCreated
	}
	c.Header("ETag", strconv.Quote(info.Version))
	writeRoomJSON(c, status, info)
}

func (h *managementHTTP) getFile(c *gin.Context) {
	ctx, _ := classroomIdentity(c)
	info, body, err := h.admin.GetFile(ctx, h.fileOwner(c), c.Param("filename"))
	if err != nil {
		h.classroomError(c, err)
		return
	}
	writeFile(c, info.RoomFileInfo, body)
}

func (h *managementHTTP) deleteFile(c *gin.Context) {
	version, ok := quotedVersion(c)
	if !ok {
		return
	}
	ctx, _ := classroomIdentity(c)
	if err := h.admin.DeleteFile(ctx, h.fileOwner(c), c.Param("filename"), version); err != nil {
		h.classroomError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *roomHTTP) listRoomFiles(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	items, err := h.service.RoomFiles(c.Request.Context(), actor)
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, gin.H{classroomItems: items})
}

func (h *roomHTTP) getRoomFile(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	info, body, err := h.service.RoomFile(c.Request.Context(), actor, c.Param("filename"))
	if err != nil {
		roomError(c, err)
		return
	}
	writeFile(c, info, body)
}

func (h *roomHTTP) executionPreparation(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	result, err := h.service.ExecutionPreparation(c.Request.Context(), actor)
	if errors.Is(err, access.ErrClientForbidden) {
		c.Header("Cache-Control", noStore)
		writeAPIError(c, http.StatusForbidden, "forbidden", http.StatusText(http.StatusForbidden))
		return
	}
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func validateDatasetPath(c *gin.Context) {
	path := c.Request.URL.Path
	if !strings.HasPrefix(path, "/api/v1/") {
		c.Next()
		return
	}
	_, name, file := strings.Cut(path, "/files/")
	if file && !storage.ValidFileName(name) {
		c.Header("Cache-Control", noStore)
		roomError(c, collaboration.ErrInvalidRequest)
		return
	}
	c.Next()
}

func acceptsGzip(header string) bool {
	wildcard := false
	for item := range strings.SplitSeq(strings.ToLower(header), ",") {
		coding, parameters, _ := strings.Cut(strings.TrimSpace(item), ";")
		allowed := true
		for parameter := range strings.SplitSeq(parameters, ";") {
			if value, ok := strings.CutPrefix(strings.TrimSpace(parameter), "q="); ok {
				quality, err := strconv.ParseFloat(value, 64)
				allowed = err == nil && quality > 0 && quality <= 1
			}
		}
		if coding == "gzip" {
			return allowed
		}
		if coding == "*" {
			wildcard = allowed
		}
	}
	return wildcard
}
