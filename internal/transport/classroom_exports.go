package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const classroomExportRoomMissing = "room_not_found"

// ClassroomCurrentAuthority must revalidate current credentials/configuration,
// including the actual admin cookie/session. It returns errors without writing a
// response. Middleware's initial PrincipalAdmin alone is insufficient here.
type ClassroomCurrentAuthority func(*gin.Context, storage.Principal) error

type classroomHTTPArtifact interface {
	Validate(context.Context) error
	Info() storage.ClassroomArtifactInfo
	Open(context.Context) (io.ReadCloser, error)
	Close() error
}
type classroomExportPreparation func(context.Context, storage.Principal, string, string) (classroomHTTPArtifact, error)

// ClassroomExportsHTTP delivers already staged artifacts; no routes are registered
// by its constructor. Management authentication middleware remains mandatory.
type ClassroomExportsHTTP struct {
	prepare   classroomExportPreparation
	authorize ClassroomCurrentAuthority
	logger    *zap.Logger
}

func NewClassroomExportsHTTP(service *storage.ClassroomExports, authorize ClassroomCurrentAuthority, logger *zap.Logger) *ClassroomExportsHTTP {
	return newClassroomExportsHTTP(func(ctx context.Context, p storage.Principal, id, kind string) (classroomHTTPArtifact, error) {
		if service == nil {
			return nil, errors.ErrUnsupported
		}
		if kind == "" {
			artifact, err := service.PrepareGroupPack(ctx, p, id)
			if err != nil {
				return nil, fmt.Errorf("prepare HTTP group artifact: %w", err)
			}
			return artifact, nil
		}
		artifact, err := service.PrepareArtifact(ctx, p, id, kind)
		if err != nil {
			return nil, fmt.Errorf("prepare HTTP room artifact: %w", err)
		}
		return artifact, nil
	}, authorize, logger)
}

func newClassroomExportsHTTP(prepare classroomExportPreparation, authorize ClassroomCurrentAuthority, logger *zap.Logger) *ClassroomExportsHTTP {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &ClassroomExportsHTTP{prepare: prepare, authorize: authorize, logger: logger.Named("classroom_exports")}
}
func (h *ClassroomExportsHTTP) Group(c *gin.Context) { h.deliver(c, "") }
func (h *ClassroomExportsHTTP) Room(c *gin.Context) {
	kind := c.Param("kind")
	if kind == "" {
		h.failure(c, storage.ErrArtifactNotFound)
		return
	}
	h.deliver(c, kind)
}

func (h *ClassroomExportsHTTP) deliver(c *gin.Context, kind string) {
	if c.Request.Context().Err() != nil {
		return
	}
	id := strings.ToLower(c.Param("id"))
	if !validBrowserID(id) {
		c.Header("Cache-Control", noStore)
		writeAPIError(c, http.StatusNotFound, "resource_not_found", "Resource not found")
		return
	}
	ctx, actor := classroomIdentity(c)
	if actor.Kind != storage.PrincipalAdmin && actor.Kind != storage.PrincipalAPI {
		c.Header("Cache-Control", noStore)
		writeAPIError(c, http.StatusForbidden, "forbidden", "Management authority is required")
		return
	}
	if h.prepare == nil || h.authorize == nil {
		h.failure(c, errors.ErrUnsupported)
		return
	}
	artifact, err := h.prepare(ctx, actor, id, kind)
	if err != nil {
		h.failure(c, err)
		return
	}
	if artifact == nil {
		h.failure(c, errors.ErrUnsupported)
		return
	}
	defer func() {
		if err := artifact.Close(); err != nil {
			h.logger.Error("close export artifact failed")
		}
	}()
	reader, err := artifact.Open(ctx)
	if err != nil {
		h.failure(c, err)
		return
	}
	// Info belongs to these staged bytes, not a separately reread management list.
	info := artifact.Info()
	if err = classroomDeliveryInfo(info); err != nil {
		h.failure(c, err)
		return
	}
	if err = h.authorize(c, actor); err != nil {
		h.failure(c, err)
		return
	}
	if ctx.Err() != nil || c.Request.Context().Err() != nil || c.Writer.Written() {
		return
	}
	if err = artifact.Validate(ctx); err != nil {
		h.failure(c, err)
		return
	}
	classroomArtifactHeaders(c, info, kind != "")
	c.Status(http.StatusOK)
	c.Writer.WriteHeaderNow()
	if _, err = io.CopyN(c.Writer, reader, info.Size); err != nil {
		// Headers/body may already be visible. Never append an error JSON or credentials.
		h.logger.Warn("artifact delivery interrupted")
	}
}

func classroomDeliveryInfo(info storage.ClassroomArtifactInfo) error {
	if info.Size < 0 || info.AsOf.IsZero() || info.Filename == "" || strings.ContainsAny(info.Filename, "\"/\\\r\n\x00") {
		return fmt.Errorf("invalid staged artifact metadata: %w", errors.ErrUnsupported)
	}
	switch info.ContentType {
	case "application/zip", "application/json", "text/plain; charset=utf-8":
		return nil
	default:
		return fmt.Errorf("invalid staged artifact type: %w", errors.ErrUnsupported)
	}
}

func classroomArtifactHeaders(c *gin.Context, info storage.ClassroomArtifactInfo, individual bool) {
	c.Header("Content-Type", info.ContentType)
	c.Header("Content-Length", strconv.FormatInt(info.Size, 10))
	c.Header("Content-Disposition", "attachment; filename=\""+info.Filename+"\"")
	c.Header("Cache-Control", noStore)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("X-PotamPad-As-Of", info.AsOf.UTC().Format(time.RFC3339Nano))
	c.Header("X-PotamPad-Is-Final", strconv.FormatBool(info.IsFinal))
	if individual {
		for key, value := range map[string]int64{"X-PotamPad-Event-Seq": info.EventSeq, "X-PotamPad-Review-Seq": info.ReviewSeq, "X-PotamPad-Revision": info.Revision, "X-PotamPad-Metadata-Version": info.MetadataVersion} {
			c.Header(key, strconv.FormatInt(value, 10))
		}
	}
}

func (h *ClassroomExportsHTTP) failure(c *gin.Context, err error) {
	if c.Request.Context().Err() != nil {
		return
	}
	c.Header("Cache-Control", noStore)
	status, code := http.StatusInternalServerError, "internal_error"
	switch {
	case errors.Is(err, export.ErrArchiveBusy):
		status, code = http.StatusServiceUnavailable, "archive_busy"
		c.Header("Retry-After", "1")
	case errors.Is(err, export.ErrArchiveTooLarge):
		status, code = http.StatusRequestEntityTooLarge, "archive_too_large"
	case errors.Is(err, export.ErrArchiveStorage), errors.Is(err, context.Canceled):
		status, code = http.StatusInsufficientStorage, "archive_storage_unavailable"
	case errors.Is(err, storage.ErrArtifactNotFound):
		status, code = http.StatusNotFound, "artifact_not_found"
	case errors.Is(err, storage.ErrArtifactUnavailable):
		status, code = http.StatusConflict, "artifact_unavailable"
	case errors.Is(err, storage.ErrGroupNotFound):
		status, code = http.StatusNotFound, "group_not_found"
	case errors.Is(err, storage.ErrRoomNotFound):
		status, code = http.StatusNotFound, classroomExportRoomMissing
	case errors.Is(err, access.ErrAPIRequired):
		status, code = http.StatusUnauthorized, "invalid_token"
	case errors.Is(err, admin.ErrSessionRequired):
		status, code = http.StatusUnauthorized, "admin_session_required"
	case errors.Is(err, admin.ErrInvalidToken):
		status, code = http.StatusUnauthorized, "invalid_admin_token"
	default:
		h.logger.Error("artifact request failed")
	}
	writeAPIError(c, status, code, http.StatusText(status))
}
