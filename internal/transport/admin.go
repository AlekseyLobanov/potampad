package transport

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/health"

	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	adminCookie       = "potampad_admin"
	adminCookiePath   = "/api/v1"
	adminPath         = "/api/v1/admin"
	adminSettingsPath = adminPath + "/settings"
	adminRoomsPath    = adminPath + "/rooms"
)

type adminHTTP struct {
	diagnostic *health.Service
	*roomHTTP
	admin         *admin.Service
	metricsConfig config.Metrics
}

func (h *adminHTTP) handlers() map[route]gin.HandlerFunc {
	return map[route]gin.HandlerFunc{
		{http.MethodPost, adminSessionPath}:               h.login,
		{http.MethodGet, adminSessionPath}:                h.getSession,
		{http.MethodDelete, adminSessionPath}:             h.logout,
		{http.MethodGet, adminPath + "/health"}:           h.getHealth,
		{http.MethodGet, adminMetricsPath}:                h.getMetrics,
		{http.MethodGet, adminMetricsHistoryPath}:         h.getMetricsHistory,
		{http.MethodGet, adminSettingsPath}:               h.getSettings,
		{http.MethodPatch, adminSettingsPath}:             h.patchSettings,
		{http.MethodGet, adminRoomsPath}:                  h.listRooms,
		{http.MethodPost, adminRoomsPath}:                 h.createRoom,
		{http.MethodPost, adminRoomsPath + "/:id/review"}: h.delegate,
		{http.MethodDelete, adminRoomsPath + "/:id"}:      h.deleteRoom,
	}
}

func (h *adminHTTP) authenticate(c *gin.Context, mutation bool) (admin.Session, string, bool) {
	if c.GetHeader("Authorization") != "" {
		adminError(c, admin.ErrSessionRequired)
		return admin.Session{}, "", false
	}
	var raw string
	var session admin.Session
	err := admin.ErrSessionRequired
	for _, cookie := range c.Request.Cookies() {
		if cookie.Name == adminCookie && len(cookie.Value) <= maxTokenLength {
			session, err = h.admin.Session(cookie.Value, time.Now())
			if err == nil {
				raw = cookie.Value
				break
			}
		}
	}
	if err != nil {
		adminError(c, err)
		if c.FullPath() != adminSessionPath || c.Request.Method != http.MethodGet {
			requestLog(c).Named("admin").Warn("administrator session rejected",
				zap.Int("status", c.Writer.Status()), zap.String("code", c.GetString(apiErrorCodeKey)))
		}
		return admin.Session{}, "", false
	}
	if mutation && !h.allowMutation(c, false) {
		return admin.Session{}, "", false
	}
	return session, raw, true
}

func (h *adminHTTP) login(c *gin.Context) {
	var req struct {
		Token string `json:"token"`
	}
	logger := requestLog(c).Named("admin")
	if h.allowMutation(c, false) && decodeRoomJSON(c, &req, false) {
		session, raw, err := h.admin.Login(req.Token, c.ClientIP(), time.Now())
		if err == nil {
			logger.Info("administrator login succeeded")
			h.writeCookie(c, adminCookie, adminPath, "", time.Unix(0, 0), true)
			h.writeCookie(c, adminCookie, adminCookiePath, raw, session.ExpiresAt, false)
			writeRoomJSON(c, http.StatusOK, session)
			return
		}
		adminError(c, err)
	}
	logger.Warn("administrator login rejected", zap.Int("status", c.Writer.Status()), zap.String("code", c.GetString(apiErrorCodeKey)))
}

func (h *adminHTTP) getSession(c *gin.Context) {
	if session, raw, ok := h.authenticate(c, false); ok {
		h.writeCookie(c, adminCookie, adminPath, "", time.Unix(0, 0), true)
		h.writeCookie(c, adminCookie, adminCookiePath, raw, session.ExpiresAt, false)
		writeRoomJSON(c, http.StatusOK, session)
	}
}

func (h *adminHTTP) logout(c *gin.Context) {
	if _, raw, ok := h.authenticate(c, true); ok {
		h.admin.Logout(raw)
		requestLog(c).Named("admin").Info("administrator logged out")
		h.writeCookie(c, adminCookie, adminPath, "", time.Unix(0, 0), true)
		h.writeCookie(c, adminCookie, adminCookiePath, "", time.Unix(0, 0), true)
		c.Status(http.StatusNoContent)
	}
}

func (h *adminHTTP) getSettings(c *gin.Context) {
	if _, _, ok := h.authenticate(c, false); !ok {
		return
	}
	result, err := h.admin.Settings(c.Request.Context())
	if err != nil {
		adminError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *adminHTTP) patchSettings(c *gin.Context) {
	if _, _, ok := h.authenticate(c, true); !ok {
		return
	}
	var req struct {
		Version   *int64             `json:"expected_version"`
		Overrides settings.Overrides `json:"overrides"`
	}
	if !decodeRoomJSON(c, &req, false) {
		return
	}
	if req.Version == nil {
		adminError(c, admin.ErrInvalidSettings)
		return
	}
	result, err := h.admin.PatchSettings(c.Request.Context(), *req.Version, req.Overrides)
	if err != nil {
		adminError(c, err)
		return
	}
	requestLog(c).Named("admin").Info("administrator settings updated", zap.Int64("previous_version", *req.Version),
		zap.Int64("version", result.Version), zap.Strings("updated_keys", slices.Sorted(maps.Keys(req.Overrides))))
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *adminHTTP) listRooms(c *gin.Context) {
	if _, _, ok := h.authenticate(c, false); !ok {
		return
	}
	const pageSize = 25
	limit, err := strconv.Atoi(c.DefaultQuery("limit", strconv.Itoa(pageSize)))
	if err != nil {
		writeAPIError(c, http.StatusBadRequest, "invalid_request", "Invalid page limit")
		return
	}
	order, err := storage.ParseAdminRoomOrder(c.Query("sort"), c.Query("order"))
	if err != nil {
		adminError(c, err)
		return
	}
	result, err := h.admin.Rooms(c.Request.Context(), c.Query("alias"), c.Query("cursor"), limit, order, h.presence, time.Now())
	if err != nil {
		adminError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *adminHTTP) createRoom(c *gin.Context) {
	if _, _, ok := h.authenticate(c, true); !ok {
		return
	}
	var req room.CreateRequest
	if !decodeRoomJSON(c, &req, true) || !checkMode(c, req.SessionMode) {
		return
	}
	result, token, err := h.service.CreateAsAdmin(c.Request.Context(), req, c.ClientIP())
	if err != nil {
		roomError(c, err)
		return
	}
	requestLog(c).Named("room").Info("room created", zap.String("room_id", result.Room.ID), zap.String("source", "admin"))
	if req.SessionMode != bearerMode {
		h.writeSessionCookie(c, result.Room.Alias, token, result.Session.ExpiresAt)
	}
	writeRoomJSON(c, http.StatusCreated, result)
}

func (h *adminHTTP) delegate(c *gin.Context) {
	session, _, ok := h.authenticate(c, true)
	if !ok {
		return
	}
	joined, token, err := h.admin.Review(c.Request.Context(), c.Param("id"), session)
	if err != nil {
		adminError(c, err)
		return
	}
	h.writeRoomCookie(c, reviewCookie, joined.Room.Alias, token, joined.Session.ExpiresAt, false)
	writeRoomJSON(c, http.StatusCreated, gin.H{
		"room": room.Info(joined.Room), "session": joined.Session, "room_url": "/r/" + joined.Room.Alias,
	})
}

func (h *adminHTTP) deleteRoom(c *gin.Context) {
	if _, _, ok := h.authenticate(c, true); !ok {
		return
	}
	alias, err := h.admin.DeleteRoom(c.Request.Context(), c.Param("id"))
	if err != nil {
		adminError(c, err)
		return
	}
	if alias != "" {
		h.hub.Notify(alias)
	}
	c.Status(http.StatusNoContent)
}

func adminError(c *gin.Context, err error) {
	setRateRetry(c, err)
	c.Header("Cache-Control", noStore)
	switch {
	case errors.Is(err, admin.ErrInvalidToken):
		writeAPIError(c, http.StatusUnauthorized, "invalid_admin_token", "Administrator token is invalid")
	case errors.Is(err, admin.ErrSessionRequired):
		writeAPIError(c, http.StatusUnauthorized, "admin_session_required", "A valid administrator session is required")
	case errors.Is(err, admin.ErrRateLimited):
		writeAPIError(c, http.StatusTooManyRequests, "rate_limited", "Too many administrator login requests")
	case errors.Is(err, admin.ErrInvalidSettings):
		if validation, ok := errors.AsType[*settings.ValidationError](err); ok {
			writeAPIErrorDetails(c, http.StatusBadRequest, "invalid_request", "Review the highlighted settings and try again.", map[string]any{"issues": validation.Issues})
		} else {
			writeAPIError(c, http.StatusBadRequest, "invalid_request", "The settings request is incomplete. Reload settings and try again.")
		}
	default:
		roomError(c, err)
	}
}
