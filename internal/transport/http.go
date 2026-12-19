package transport

import (
	"context"
	"crypto/rand"
	"net/http"
	"strings"
	"time"

	"example.com/potampad/backend/internal/config"
	"example.com/potampad/backend/internal/webui"
	"github.com/gin-gonic/gin"
)

const (
	scaffoldStage    = "scaffold"
	stageKey         = "stage"
	statusKey        = "status"
	readinessTimeout = 2 * time.Second
	requestIDHeader  = "X-Request-ID"
	adminSessionPath = "/api/v1/admin/session"
)

type Pinger interface{ PingContext(context.Context) error }

// NewRouter exposes only health and capabilities; all domain routes fail closed.
func NewRouter(cfg config.Config, db Pinger) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		defer func() {
			if recover() != nil {
				writeAPIError(c, http.StatusInternalServerError, "internal_error", "Internal server error")
			}
		}()
		c.Next()
	})
	// Do not install Gin's request logger: request paths and data can be private.
	r.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{statusKey: "ok", stageKey: scaffoldStage}) })
	r.GET("/readyz", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), readinessTimeout)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{statusKey: "unavailable"})
			return
		}
		c.JSON(http.StatusOK, gin.H{statusKey: "database_reachable", stageKey: scaffoldStage})
	})
	r.GET("/api/v1/capabilities", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{stageKey: scaffoldStage, "protocol_version": 1, "room_operations_available": false, "public_creation_enabled": cfg.Creation.PublicCreationEnabled, "alias": cfg.Alias, "languages": cfg.RoomDefaults.AllowedLanguages})
	})
	for _, route := range plannedRoutes() {
		r.Handle(route.method, route.path, notImplemented)
	}
	static := webui.Handler()
	r.NoRoute(func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, "/api/") {
			writeAPIError(c, http.StatusNotFound, "not_found", "API route not found")
			return
		}
		static.ServeHTTP(c.Writer, c.Request)
	})
	return r
}

func notImplemented(c *gin.Context) {
	writeAPIError(c, http.StatusNotImplemented, "not_implemented", "This API operation is not implemented")
}

type apiError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

type errorEnvelope struct {
	Error     apiError `json:"error"`
	RequestID string   `json:"request_id"`
}

func writeAPIError(c *gin.Context, status int, code, message string) {
	requestID := rand.Text()
	c.Header(requestIDHeader, requestID)
	c.AbortWithStatusJSON(status, errorEnvelope{
		Error:     apiError{Code: code, Message: message, Details: map[string]any{}},
		RequestID: requestID,
	})
}

type route struct{ method, path string }

func plannedRoutes() []route {
	return []route{
		{http.MethodPost, "/api/v1/rooms"},
		{http.MethodPost, "/api/v1/rooms/:alias/join"},
		{http.MethodPost, "/api/v1/rooms/:alias/reviewer"},
		{http.MethodPost, "/api/v1/rooms/:alias/reviewer-links"},
		{http.MethodGet, "/api/v1/rooms/:alias/session"},
		{http.MethodDelete, "/api/v1/rooms/:alias/session"},
		{http.MethodGet, "/api/v1/rooms/:alias"},
		{http.MethodGet, "/api/v1/rooms/:alias/settings"},
		{http.MethodPatch, "/api/v1/rooms/:alias/participant"},
		{http.MethodPost, "/api/v1/rooms/:alias/clients"},
		{http.MethodGet, "/api/v1/rooms/:alias/document"},
		{http.MethodPatch, "/api/v1/rooms/:alias/document"},
		{http.MethodPost, "/api/v1/rooms/:alias/updates"},
		{http.MethodGet, "/api/v1/rooms/:alias/clients/:client_id/batches/:batch_id"},
		{http.MethodGet, "/api/v1/rooms/:alias/sync"},
		{http.MethodGet, "/api/v1/rooms/:alias/ws"},
		{http.MethodGet, "/api/v1/rooms/:alias/events"},
		{http.MethodGet, "/api/v1/rooms/:alias/presence"},
		{http.MethodPost, "/api/v1/rooms/:alias/presence"},
		{http.MethodPost, "/api/v1/rooms/:alias/close"},
		{http.MethodPost, "/api/v1/rooms/:alias/history-boundary"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/groups"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/events"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/revisions"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/revisions/:revision"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/diff"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/analytics"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/export"},
		{http.MethodPost, adminSessionPath},
		{http.MethodGet, adminSessionPath},
		{http.MethodDelete, adminSessionPath},
		{http.MethodGet, "/api/v1/admin/settings"},
		{http.MethodPatch, "/api/v1/admin/settings"},
		{http.MethodGet, "/api/v1/admin/rooms"},
		{http.MethodPost, "/api/v1/admin/rooms"},
		{http.MethodPost, "/api/v1/admin/rooms/:id/review"},
		{http.MethodDelete, "/api/v1/admin/rooms/:id"},
	}
}
