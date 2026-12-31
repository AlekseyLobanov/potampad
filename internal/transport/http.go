package transport

import (
	"context"
	"database/sql"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/health"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"

	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/buildinfo"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/AlekseyLobanov/potampad/internal/webui"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	scaffoldStage           = "scaffold"
	stageKey                = "stage"
	statusKey               = "status"
	readinessTimeout        = 2 * time.Second
	requestIDHeader         = "X-Request-ID"
	apiErrorCodeKey         = "apiErrorCode"
	adminSessionPath        = "/api/v1/admin/session"
	roomPresencePath        = "/api/v1/rooms/:alias/presence"
	roomPollingPresencePath = "/api/v1/rooms/:alias/presence/polling"
	roomDocumentPath        = "/api/v1/rooms/:alias/document"
	roomSessionPath         = "/api/v1/rooms/:alias/session"
)

type Pinger interface{ PingContext(context.Context) error }

// NewRouter registers available handlers and keeps unfinished operations fail-closed.
func NewRouter(cfg config.Config, db Pinger, services ...*room.Service) *gin.Engine {
	var service *room.Service
	if len(services) > 0 {
		service = services[0]
	}
	return newRouter(cfg, db.PingContext, poolStats(db), service, nil, nil, nil, zap.NewNop())
}

func NewAppRouter(cfg config.Config, db *sql.DB, service *room.Service, administrator *admin.Service, live *presence.Service, hub *realtime.Hub, ready *storage.Readiness, logger *zap.Logger, exports ...*storage.ClassroomExports) *gin.Engine {
	router, _ := NewManagedAppRouter(cfg, db, service, administrator, live, hub, ready, logger, nil, exports...)
	return router
}

// NewManagedAppRouter returns the router and a context-owned metrics worker.
// The caller starts the worker only once and cancels it at shutdown.
func NewManagedAppRouter(cfg config.Config, db *sql.DB, service *room.Service, administrator *admin.Service, live *presence.Service, hub *realtime.Hub, ready *storage.Readiness, logger *zap.Logger, store *storage.Rooms, exports ...*storage.ClassroomExports) (*gin.Engine, func(context.Context)) {
	diagnostic := ready.Health
	if diagnostic == nil {
		diagnostic = health.New(ready, func() bool { return true }, logger)
		diagnostic.MarkRunning()
	}
	enabled := administrator != nil && strings.TrimSpace(cfg.Admin.Token) != "" && len(exports) > 0 && exports[0] != nil
	var staging *atomic.Bool
	if enabled {
		staging = exports[0].ReadyFlag()
	}
	diagnostic.Passive("classroom_exports", enabled, staging, "staging_unavailable")
	router, metrics := buildRouter(cfg, diagnostic, ready.Check, db.Stats, service, administrator, live, hub, logger.Named("transport"), db, exports...)
	if metrics == nil {
		return router, func(context.Context) {}
	}
	metrics.extra.bindStore(store)
	return router, metrics.run
}

func poolStats(db Pinger) func() sql.DBStats {
	if pool, ok := db.(interface{ Stats() sql.DBStats }); ok {
		return pool.Stats
	}
	return nil
}

func newRouter(cfg config.Config, ready func(context.Context) error, stats func() sql.DBStats, service *room.Service, administrator *admin.Service, live *presence.Service, hub *realtime.Hub, logger *zap.Logger, exports ...*storage.ClassroomExports) *gin.Engine {
	router, _ := buildRouter(cfg, nil, ready, stats, service, administrator, live, hub, logger, nil, exports...)
	return router
}

func buildRouter(cfg config.Config, diagnostic *health.Service, ready func(context.Context) error, stats func() sql.DBStats, service *room.Service, administrator *admin.Service, live *presence.Service, hub *realtime.Hub, logger *zap.Logger, db *sql.DB, exports ...*storage.ClassroomExports) (*gin.Engine, *serviceMetrics) {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	if err := r.SetTrustedProxies(cfg.Server.TrustedProxies); err != nil {
		_ = r.SetTrustedProxies(nil)
		logger.Warn("trusted proxies disabled", zap.String("reason", "invalid_proxy_configuration"),
			zap.Int("configured_proxy_count", len(cfg.Server.TrustedProxies)))
	}
	roomHandlers := configuredRoomHTTP(service, cfg, ready, stats, live, hub, db)
	var metrics *serviceMetrics
	if roomHandlers != nil {
		metrics = roomHandlers.metrics
		if metrics != nil {
			r.Use(metrics.extra.middleware)
			metrics.extra.diagnostic = diagnostic
		}
	}
	r.Use(recoverRequests(logger), validateDatasetPath)
	// Do not install Gin's request logger: request paths and data can be private.
	r.GET("/healthz", func(c *gin.Context) {
		c.Header("Cache-Control", noStore)
		c.JSON(http.StatusOK, gin.H{statusKey: "ok"})
	})
	r.GET("/readyz", readinessHandler(cfg, diagnostic, ready))
	var handlers map[route]gin.HandlerFunc
	if roomHandlers != nil {
		handlers = roomHandlers.handlers()
		r.Use(roomHandlers.admissionMiddleware)
		if metrics != nil {
			r.GET(cfg.Metrics.Endpoint(), metrics.serve)
		}
		if administrator != nil {
			roomHandlers.administrator = administrator
			adminHandlers := adminHTTP{roomHTTP: roomHandlers, admin: administrator, metricsConfig: cfg.Metrics, diagnostic: diagnostic}
			maps.Copy(handlers, adminHandlers.handlers())
			maps.Copy(handlers, adminHandlers.groupReviewHandlers())
			management := &managementHTTP{adminHTTP: &adminHandlers, adminEnabled: func() bool { return strings.TrimSpace(cfg.Admin.Token) != "" }}
			maps.Copy(handlers, management.handlers())
			maps.Copy(handlers, management.classroomHandlers())
			if len(exports) > 0 && exports[0] != nil {
				delivery := NewClassroomExportsHTTP(exports[0], management.currentExportAuthority, logger)
				handlers[route{http.MethodGet, managementPath + "/groups/:id/artifacts.zip"}] = delivery.Group
				handlers[route{http.MethodGet, managementPath + "/rooms/:id/artifacts/:kind"}] = delivery.Room
			}
			r.Use(management.middleware)
		}
	}
	r.GET("/api/v1/version", versionHandler())
	r.GET("/api/v1/capabilities", capabilitiesHandler(cfg, service, func() bool {
		return administrator != nil && len(exports) > 0 && exports[0] != nil && exports[0].Ready()
	}))
	for _, route := range plannedRoutes() {
		handler := handlers[route]
		if handler == nil {
			handler = notImplemented
			if roomHandlers != nil && strings.HasPrefix(route.path, "/api/v1/rooms/:alias/history/") {
				handler = roomHandlers.reviewRequired
			}
		}
		r.Handle(route.method, route.path, handler)
	}
	static := webui.Handler(cfg.HistorySigner().PublicKeys())
	r.NoRoute(func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, "/api/") {
			writeAPIError(c, http.StatusNotFound, "not_found", "API route not found")
			return
		}
		static.ServeHTTP(c.Writer, c.Request)
	})
	return r, metrics
}

func configuredRoomHTTP(service *room.Service, cfg config.Config, ready func(context.Context) error, stats func() sql.DBStats, live *presence.Service, hub *realtime.Hub, db *sql.DB) *roomHTTP {
	if service == nil {
		return nil
	}
	h := newRoomHTTP(service, cfg)
	if hub != nil {
		h.hub = hub
	}
	if live != nil {
		h.presence = live
	}
	if cfg.Metrics.Enabled {
		h.metrics = newServiceMetrics(h.hub, stats, cfg.Database.Driver)
		h.metrics.extra = newMonitoringMetrics(cfg, ready, h.presence, db)
		if runtime := service.Runtime(); runtime != nil {
			h.metrics.settings = runtime
		}
		if cfg.Metrics.History.Enabled {
			h.metrics.history = newMetricsHistory(cfg.Metrics.History, h.metrics.catalog)
		}
	}
	return h
}

func supportedProtocolVersions() []int {
	return []int{1, collaboration.ExecutionProtocol, collaboration.ClassroomProtocol}
}

func versionHandler() gin.HandlerFunc {
	response := struct {
		buildinfo.Info
		APIVersion                string `json:"api_version"`
		SupportedProtocolVersions []int  `json:"supported_protocol_versions"`
	}{buildinfo.Current(), "v1", supportedProtocolVersions()}
	return func(c *gin.Context) {
		writeRoomJSON(c, http.StatusOK, response)
	}
}

func capabilitiesHandler(cfg config.Config, service *room.Service, classroom ...func() bool) gin.HandlerFunc {
	runtimes := webui.DefaultRuntimeRegistry()
	return func(c *gin.Context) {
		public := cfg.Creation.PublicCreationEnabled
		stage := scaffoldStage
		suggestedAlias := ""
		if service != nil {
			var err error
			public, err = service.PublicCreation(c.Request.Context())
			if err != nil {
				roomError(c, err)
				return
			}
			stage = "v1"
			if public && cfg.Alias.AllowCustom {
				suggestedAlias, err = service.SuggestAlias(c.Request.Context())
				if err != nil {
					roomError(c, err)
					return
				}
			}
		}
		response := gin.H{
			stageKey: stage, "protocol_version": collaboration.ExecutionProtocol, "supported_protocol_versions": supportedProtocolVersions(), "classroom_available": service != nil && len(classroom) > 0 && classroom[0] != nil && classroom[0](), "room_operations_available": service != nil,
			"runtime_profiles":        runtimes.Catalog(),
			"group_review_max_ttl_ms": storage.MaxGroupReviewTTL.Milliseconds(),
			"public_creation_enabled": public, "alias": cfg.Alias, "languages": cfg.RoomDefaults.AllowedLanguages,
		}
		if suggestedAlias != "" {
			response["suggested_room_alias"] = suggestedAlias
		}
		writeRoomJSON(c, http.StatusOK, response)
	}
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
	writeAPIErrorDetails(c, status, code, message, map[string]any{})
}

func writeAPIErrorDetails(c *gin.Context, status int, code, message string, details map[string]any) {
	if status == http.StatusTooManyRequests && c.Writer.Header().Get("Retry-After") == "" {
		c.Header("Retry-After", "1")
	}
	c.Set(apiErrorCodeKey, code)
	c.AbortWithStatusJSON(status, errorEnvelope{
		Error:     apiError{Code: code, Message: message, Details: details},
		RequestID: requestID(c),
	})
}

type route struct{ method, path string }

func plannedRoutes() []route {
	return append(groupReviewRoutes(), []route{
		{http.MethodPost, taskPreviewPath},
		{http.MethodPost, taskPreviewPath + "/files/:filename"},
		{http.MethodGet, taskBlocksPath},
		{http.MethodGet, managementPath + "/groups/:id/artifacts.zip"},
		{http.MethodGet, managementPath + "/rooms/:id/artifacts/:kind"},
		{http.MethodPost, managementGroupsPath + "/:id/actions"},
		{http.MethodGet, managementPath + "/operations/:id"},
		{http.MethodGet, roomFilesPath},
		{http.MethodGet, roomFilesPath + "/:filename"},
		{http.MethodGet, executionPreparationPath},
		{http.MethodGet, managementGroupsPath + "/:id/files"},
		{http.MethodPut, managementGroupsPath + "/:id/files/:filename"},
		{http.MethodGet, managementGroupsPath + "/:id/files/:filename"},
		{http.MethodDelete, managementGroupsPath + "/:id/files/:filename"},
		{http.MethodGet, managementRoomsPath + "/:id/files"},
		{http.MethodPut, managementRoomsPath + "/:id/files/:filename"},
		{http.MethodGet, managementRoomsPath + "/:id/files/:filename"},
		{http.MethodDelete, managementRoomsPath + "/:id/files/:filename"},

		{http.MethodGet, availabilityPath},
		{http.MethodGet, examStatePath},
		{http.MethodGet, admissionsPath},
		{http.MethodDelete, admissionsPath + "/:participant_id"},
		{http.MethodGet, managementAdmissionsPath},
		{http.MethodDelete, managementAdmissionsPath + "/:participant_id"},
		{http.MethodPost, challengePath},
		{http.MethodPost, roomChallengePath},
		{http.MethodGet, managementExportPath},
		{http.MethodPost, roomsPath},
		{http.MethodPost, "/api/v1/rooms/:alias/join"},
		{http.MethodPost, "/api/v1/rooms/:alias/reviewer"},
		{http.MethodPost, "/api/v1/rooms/:alias/reviewer-links"},
		{http.MethodGet, roomSessionPath},
		{http.MethodDelete, roomSessionPath},
		{http.MethodGet, "/api/v1/rooms/:alias"},
		{http.MethodGet, "/api/v1/rooms/:alias/settings"},
		{http.MethodPatch, "/api/v1/rooms/:alias/participant"},
		{http.MethodPost, "/api/v1/rooms/:alias/clients"},
		{http.MethodGet, roomDocumentPath},
		{http.MethodPatch, roomDocumentPath},
		{http.MethodPost, "/api/v1/rooms/:alias/updates"},
		{http.MethodPost, "/api/v1/rooms/:alias/sync-metrics"},
		{http.MethodPut, "/api/v1/rooms/:alias/execution/settings"},
		{http.MethodPost, "/api/v1/rooms/:alias/runs"},
		{http.MethodPost, "/api/v1/rooms/:alias/runs/:id/finish"},
		{http.MethodPost, "/api/v1/rooms/:alias/runs/:id/stop"},
		{http.MethodGet, "/api/v1/rooms/:alias/clients/:client_id/batches/:batch_id"},
		{http.MethodGet, "/api/v1/rooms/:alias/sync"},
		{http.MethodGet, "/api/v1/rooms/:alias/ws"},
		{http.MethodGet, "/api/v1/rooms/:alias/events"},
		{http.MethodGet, roomPresencePath},
		{http.MethodPost, roomPresencePath},
		{http.MethodPost, roomPollingPresencePath},
		{http.MethodPost, "/api/v1/rooms/:alias/close"},
		{http.MethodPost, "/api/v1/rooms/:alias/history-boundary"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/groups"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/feed"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/list"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/review"},
		{http.MethodPost, "/api/v1/rooms/:alias/history/notes"},
		{http.MethodPatch, "/api/v1/rooms/:alias/history/notes/:id"},
		{http.MethodPut, "/api/v1/rooms/:alias/admission"},
		{http.MethodPost, "/api/v1/rooms/:alias/review-context"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/events"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/revisions"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/revisions/:revision"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/diff"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/analytics"},
		{http.MethodGet, "/api/v1/rooms/:alias/history/export"},
		{http.MethodGet, apiTokensPath},
		{http.MethodPost, apiTokensPath},
		{http.MethodPatch, apiTokensPath + "/:id"},
		{http.MethodDelete, apiTokensPath + "/:id"},
		{http.MethodGet, managementSettingsPath},
		{http.MethodPost, managementReviewerPath},
		{http.MethodGet, managementGroupsPath},
		{http.MethodPost, managementGroupsPath},
		{http.MethodGet, managementGroupsPath + "/:id"},
		{http.MethodPatch, managementGroupsPath + "/:id"},
		{http.MethodDelete, managementGroupsPath + "/:id"},
		{http.MethodGet, managementGroupsPath + "/:id/rooms"},
		{http.MethodGet, managementGroupsPath + "/:id/summary"},
		{http.MethodGet, managementRoomsPath},
		{http.MethodPost, managementRoomsPath},
		{http.MethodGet, managementRoomsPath + "/:id"},
		{http.MethodPatch, managementRoomsPath + "/:id"},
		{http.MethodDelete, managementRoomsPath + "/:id"},
		{http.MethodPost, managementRoomsPath + "/:id/close"},
		{http.MethodGet, reviewerMetadataPath},
		{http.MethodPatch, reviewerMetadataPath},
		{http.MethodPost, adminSessionPath},
		{http.MethodGet, adminSessionPath},
		{http.MethodDelete, adminSessionPath},
		{http.MethodGet, adminMetricsPath},
		{http.MethodGet, adminPath + "/health"},
		{http.MethodGet, adminMetricsHistoryPath},
		{http.MethodGet, "/api/v1/admin/settings"},
		{http.MethodPatch, "/api/v1/admin/settings"},
		{http.MethodGet, "/api/v1/admin/rooms"},
		{http.MethodPost, "/api/v1/admin/rooms"},
		{http.MethodPost, "/api/v1/admin/rooms/:id/review"},
		{http.MethodDelete, "/api/v1/admin/rooms/:id"},
	}...)
}

func verboseRequested(raw string) bool {
	values, err := url.ParseQuery(raw)
	v := values["verbose"]
	return err == nil && len(v) == 1 && (v[0] == "" || v[0] == "1" || v[0] == boolTrue)
}

func readinessHandler(cfg config.Config, diagnostic *health.Service, ready func(context.Context) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), readinessTimeout)
		defer cancel()
		c.Header("Cache-Control", noStore)
		if diagnostic != nil {
			snapshot := diagnostic.Readiness(ctx)
			code, status := http.StatusOK, "ready"
			if !snapshot.Ready {
				code, status = http.StatusServiceUnavailable, "unavailable"
			}
			body := gin.H{statusKey: status}
			if cfg.Server.ReadinessVerbose && verboseRequested(c.Request.URL.RawQuery) {
				for key, check := range snapshot.Checks {
					switch key {
					case "lifecycle", "database", "migrations", "runtime_settings", "database_writable":
						check.CheckedAt = nil
						snapshot.Checks[key] = check
					default:
						delete(snapshot.Checks, key)
					}
				}
				body["checks"] = snapshot.Checks
			}
			c.JSON(code, body)
			return
		}
		if err := ready(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{statusKey: "unavailable"})
			return
		}
		c.JSON(http.StatusOK, gin.H{statusKey: "ready"})
	}
}

const boolTrue = "true"
