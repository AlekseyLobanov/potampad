package transport

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/protection"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	apiTokensPath          = adminPath + "/api-tokens"
	managementPath         = "/api/v1/manage"
	managementSettingsPath = managementPath + "/settings"
	managementExportPath   = managementRoomsPath + "/:id/history/export"
	managementReviewerPath = "/api/v1/manage/rooms/:id/reviewer-links"
)

type managementHTTP struct {
	adminEnabled func() bool
	*adminHTTP
}

func (h *managementHTTP) handlers() map[route]gin.HandlerFunc {
	return map[route]gin.HandlerFunc{
		{http.MethodGet, managementExportPath}:      h.exportGlobal,
		{http.MethodGet, apiTokensPath}:             h.listTokens,
		{http.MethodPost, apiTokensPath}:            h.createToken,
		{http.MethodPatch, apiTokensPath + "/:id"}:  h.changeToken,
		{http.MethodDelete, apiTokensPath + "/:id"}: h.deleteToken,
		{http.MethodGet, managementSettingsPath}:    h.settings,
		{http.MethodPost, managementReviewerPath}:   h.reviewerLink,
	}
}

type (
	managementAuthKey struct{}
	managementAuth    struct {
		Principal  storage.Principal
		Credential string
	}
)

// managementIdentity supplies the canonical global principal to management handlers.
func managementIdentity(ctx context.Context) (storage.Principal, string) {
	auth, _ := ctx.Value(managementAuthKey{}).(managementAuth)
	return auth.Principal, auth.Credential
}

func isManagementPath(path string) bool {
	return path == managementPath || strings.HasPrefix(path, managementPath+"/")
}

// middleware protects the entire prefix, including subsequently registered handlers.
func (h *managementHTTP) middleware(c *gin.Context) {
	if !isManagementPath(c.Request.URL.Path) {
		c.Next()
		return
	}
	mutation := c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead
	principal, raw, ok := h.authenticateManagement(c, mutation)
	if !ok {
		return
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), managementAuthKey{}, managementAuth{Principal: principal, Credential: raw}))
	c.Next()
}

func (h *managementHTTP) authenticateManagement(c *gin.Context, mutation bool) (storage.Principal, string, bool) {
	c.Header("Cache-Control", noStore)
	if c.GetHeader("Authorization") == "" {
		if _, _, ok := h.authenticate(c, mutation); ok {
			return storage.Principal{Kind: "admin"}, "", true
		}
		return storage.Principal{}, "", false
	}
	if decision := h.apiAttempt(c.ClientIP(), time.Now(), false); !decision.Allowed {
		c.Header("Retry-After", strconv.FormatInt(protection.RetrySeconds(decision.RetryAfter), 10))
		writeAPIError(c, http.StatusTooManyRequests, "rate_limited", "Too many API authentication attempts")
		return storage.Principal{}, "", false
	}
	credential := readCredential(c)
	if !credential.bearer || !access.ValidAPIToken(credential.raw) {
		h.apiAttempt(c.ClientIP(), time.Now(), true)
		writeAPIError(c, http.StatusUnauthorized, "invalid_token", "A valid API token is required")
		return storage.Principal{}, "", false
	}
	principal, err := h.admin.AuthenticateAPI(c.Request.Context(), credential.raw, time.Now())
	if err != nil {
		if errors.Is(err, access.ErrAPIRequired) {
			h.apiAttempt(c.ClientIP(), time.Now(), true)
		}
		h.managementError(c, err)
		return storage.Principal{}, "", false
	}
	if mutation && !h.allowMutation(c, true) {
		return storage.Principal{}, "", false
	}
	return principal, credential.raw, true
}

func (h *managementHTTP) apiAttempt(address string, now time.Time, failed bool) protection.Decision {
	if failed {
		return h.service.Limiter().Allow("api_auth", address, now)
	}
	return h.service.Limiter().Check("api_auth", address, now)
}

func (h *managementHTTP) settings(c *gin.Context) {
	result, err := h.admin.Settings(c.Request.Context())
	if err != nil {
		adminError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, gin.H{"values": result.Values})
}

func (h *managementHTTP) createToken(c *gin.Context) {
	if _, _, ok := h.authenticate(c, true); !ok {
		return
	}
	var req struct {
		Label     string     `json:"label"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if !decodeRoomJSON(c, &req, false) {
		return
	}
	token, secret, err := h.admin.CreateAPIToken(c.Request.Context(), req.Label, req.ExpiresAt, time.Now())
	if err != nil {
		adminError(c, err)
		return
	}
	requestLog(c).Named("management").Info("API token created", zap.String("token_id", token.ID))
	writeRoomJSON(c, http.StatusCreated, struct {
		storage.APIToken
		Secret string `json:"secret"`
	}{token, secret})
}

func (h *managementHTTP) listTokens(c *gin.Context) {
	if _, _, ok := h.authenticate(c, false); !ok {
		return
	}
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil || limit < 1 || limit > 100 {
		writeAPIError(c, http.StatusBadRequest, "invalid_request", "Invalid page limit")
		return
	}
	tokens, err := h.admin.ListAPITokens(c.Request.Context(), c.Query("cursor"), limit+1)
	if err != nil {
		adminError(c, err)
		return
	}

	var next *string
	if len(tokens) > limit {
		cursor := tokens[limit-1].Cursor()
		next = &cursor
		tokens = tokens[:limit]
	}
	writeRoomJSON(c, http.StatusOK, gin.H{"items": tokens, "next_cursor": next})
}

func (h *managementHTTP) changeToken(c *gin.Context) {
	if _, _, ok := h.authenticate(c, true); !ok {
		return
	}
	var req struct {
		Disabled *bool `json:"disabled"`
	}
	if !decodeRoomJSON(c, &req, false) {
		return
	}
	if req.Disabled == nil {
		writeAPIError(c, http.StatusBadRequest, "invalid_request", "disabled is required")
		return
	}
	if err := h.admin.ChangeAPIToken(c.Request.Context(), c.Param("id"), req.Disabled, time.Now()); err != nil {
		adminError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, gin.H{"id": c.Param("id"), "disabled": *req.Disabled})
}

func (h *managementHTTP) deleteToken(c *gin.Context) {
	if _, _, ok := h.authenticate(c, true); !ok {
		return
	}
	if err := h.admin.ChangeAPIToken(c.Request.Context(), c.Param("id"), nil, time.Now()); err != nil {
		adminError(c, err)
		return
	}
	c.Header("Cache-Control", noStore)
	c.Status(http.StatusNoContent)
}

func (h *managementHTTP) reviewerLink(c *gin.Context) {
	principal, raw := managementIdentity(c.Request.Context())
	secret, url, err := h.admin.ManagementReviewerLink(c.Request.Context(), c.Param("id"), principal, raw, time.Now())
	if err != nil {
		h.managementError(c, err)
		return
	}
	requestLog(c).Named("management").Info("reviewer link issued", zap.String("room_id", c.Param("id")), zap.String("actor_kind", principal.Kind), zap.String("actor_id", principal.ID))
	writeRoomJSON(c, http.StatusCreated, room.ReviewerLink{Secret: secret, URL: url})
}

func (h *managementHTTP) managementError(c *gin.Context, err error) {
	if errors.Is(err, access.ErrAPIRequired) {
		writeAPIError(c, http.StatusUnauthorized, "invalid_token", "A valid API token is required")
		return
	}
	adminError(c, err)
}

// currentExportAuthority rechecks live credentials after the potentially long build.
func (h *managementHTTP) currentExportAuthority(c *gin.Context, p storage.Principal) error {
	if p.Kind == storage.PrincipalAPI {
		_, raw := managementIdentity(c.Request.Context())
		current, err := h.admin.AuthenticateAPI(c.Request.Context(), raw, time.Now())
		if err != nil {
			return fmt.Errorf("recheck export API authority: %w", err)
		}
		if current != p {
			return access.ErrAPIRequired
		}
		return nil
	}
	if p.Kind != storage.PrincipalAdmin || (h.adminEnabled == nil || !h.adminEnabled()) {
		return admin.ErrSessionRequired
	}
	for _, cookie := range c.Request.Cookies() {
		if cookie.Name == adminCookie && len(cookie.Value) <= maxTokenLength {
			if _, err := h.admin.Session(cookie.Value, time.Now()); err == nil {
				return nil
			}
		}
	}
	return admin.ErrSessionRequired
}

func (h *managementHTTP) createRoomGlobal(c *gin.Context) {
	principal, _ := managementIdentity(c.Request.Context())
	var req room.CreateRequest
	if !decodeRoomJSON(c, &req, false) || !checkMode(c, req.SessionMode) {
		return
	}
	if principal.Kind == storage.PrincipalAPI && req.SessionMode == "" {
		req.SessionMode = bearerMode
	}
	created, token, err := h.service.CreateAsAdmin(c.Request.Context(), req, c.ClientIP())
	if err != nil {
		roomError(c, err)
		return
	}
	if req.SessionMode != bearerMode {
		h.writeSessionCookie(c, created.Room.Alias, token, created.Session.ExpiresAt)
	}
	requestLog(c).Named("management").Info("room created", zap.String("room_id", created.Room.ID), zap.String("actor_kind", principal.Kind), zap.String("actor_id", principal.ID))
	writeRoomJSON(c, http.StatusCreated, created)
}

func (h *managementHTTP) exportGlobal(c *gin.Context) {
	if h.metrics != nil {
		started := time.Now()
		defer h.metrics.export.observe(started)
	}
	principal, raw := managementIdentity(c.Request.Context())
	cut, err := h.admin.ExportAsPrincipal(c.Request.Context(), c.Param("id"), principal, raw, time.Now())
	if err != nil {
		h.managementError(c, err)
		return
	}
	requestLog(c).Named("management").Info("room history exported", zap.String("room_id", cut.RoomID), zap.String("actor_kind", principal.Kind), zap.String("actor_id", principal.ID))
	h.writeHistoryExport(c, cut)
}
