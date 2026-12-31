package transport

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/alias"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/protection"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/AlekseyLobanov/potampad/logging"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const maxRoomBody = 16 << 10

type roomHTTP struct {
	signer          *export.Signer
	protection      func() config.Protection
	pow             *protection.PoW
	administrator   *admin.Service
	service         *room.Service
	origin          *url.URL
	insecureCookies bool
	presence        *presence.Service
	hub             *realtime.Hub
	metrics         *serviceMetrics
	presenceNames   presenceNameLocks
}

func newRoomHTTP(service *room.Service, cfg config.Config) *roomHTTP {
	origin, _ := url.Parse(cfg.Server.PublicURL)
	policy := func() config.Protection {
		if runtime := service.Runtime(); runtime != nil {
			return runtime.Protection()
		}
		return cfg.Protection
	}
	return &roomHTTP{
		signer:          cfg.HistorySigner(),
		protection:      policy,
		pow:             protection.NewPoW(policy, cfg.Protection.PoW.Secret),
		service:         service,
		origin:          origin,
		insecureCookies: cfg.Server.AllowInsecureHTTP && origin != nil && origin.Scheme == "http",
		presence:        presence.NewService(),
		hub:             realtime.NewHub(),
	}
}

func (h *roomHTTP) handlers() map[route]gin.HandlerFunc {
	return map[route]gin.HandlerFunc{
		{http.MethodPost, taskPreviewPath}:                                            h.taskPreview,
		{http.MethodPost, taskPreviewPath + "/files/:filename"}:                       h.taskPreviewFile,
		{http.MethodGet, taskBlocksPath}:                                              h.reviewerTaskBlocks,
		{http.MethodGet, roomFilesPath}:                                               h.listRoomFiles,
		{http.MethodGet, roomFilesPath + "/:filename"}:                                h.getRoomFile,
		{http.MethodGet, executionPreparationPath}:                                    h.executionPreparation,
		{http.MethodGet, availabilityPath}:                                            h.availability,
		{http.MethodGet, examStatePath}:                                               h.examState,
		{http.MethodGet, admissionsPath}:                                              h.listAdmissions,
		{http.MethodDelete, admissionsPath + "/:participant_id"}:                      h.revokeAdmission,
		{http.MethodGet, reviewerMetadataPath}:                                        h.getReviewerMetadata,
		{http.MethodPatch, reviewerMetadataPath}:                                      h.patchReviewerMetadata,
		{http.MethodPost, roomChallengePath}:                                          h.challenge,
		{http.MethodPost, challengePath}:                                              h.challenge,
		{http.MethodPut, "/api/v1/rooms/:alias/execution/settings"}:                   h.setExecution,
		{http.MethodPost, "/api/v1/rooms/:alias/runs"}:                                h.startRun,
		{http.MethodPost, "/api/v1/rooms/:alias/runs/:id/finish"}:                     h.finishRun,
		{http.MethodPost, "/api/v1/rooms/:alias/runs/:id/stop"}:                       h.stopRun,
		{http.MethodPost, "/api/v1/rooms/:alias/sync-metrics"}:                        h.reportSyncMetrics,
		{http.MethodPost, roomsPath}:                                                  h.create,
		{http.MethodPost, "/api/v1/rooms/:alias/join"}:                                h.join,
		{http.MethodPost, "/api/v1/rooms/:alias/reviewer"}:                            h.exchangeReviewer,
		{http.MethodPost, "/api/v1/rooms/:alias/reviewer-links"}:                      h.reviewerLink,
		{http.MethodGet, roomSessionPath}:                                             h.session,
		{http.MethodDelete, roomSessionPath}:                                          h.logout,
		{http.MethodGet, "/api/v1/rooms/:alias"}:                                      h.metadata,
		{http.MethodGet, "/api/v1/rooms/:alias/settings"}:                             h.settings,
		{http.MethodPost, "/api/v1/rooms/:alias/clients"}:                             h.bootstrap,
		{http.MethodGet, "/api/v1/rooms/:alias/sync"}:                                 h.sync,
		{http.MethodPost, "/api/v1/rooms/:alias/updates"}:                             h.push,
		{http.MethodGet, "/api/v1/rooms/:alias/clients/:client_id/batches/:batch_id"}: h.receipt,
		{http.MethodGet, roomDocumentPath}:                                            h.document,
		{http.MethodPatch, roomDocumentPath}:                                          h.language,
		{http.MethodPatch, "/api/v1/rooms/:alias/participant"}:                        h.rename,
		{http.MethodGet, "/api/v1/rooms/:alias/ws"}:                                   h.webSocket,
		{http.MethodGet, "/api/v1/rooms/:alias/events"}:                               h.events,
		{http.MethodGet, roomPresencePath}:                                            h.readPresence,
		{http.MethodPost, "/api/v1/rooms/:alias/close"}:                               h.closeRoom,
		{http.MethodPut, "/api/v1/rooms/:alias/admission"}:                            h.setAdmission,
		{http.MethodPost, "/api/v1/rooms/:alias/history-boundary"}:                    h.historyBoundary,
		{http.MethodPost, roomPresencePath}:                                           h.postPresence,
		{http.MethodPost, roomPollingPresencePath}:                                    h.registerPollingPresence,
		{http.MethodGet, "/api/v1/rooms/:alias/history/groups"}:                       h.historyView(history.GroupsView),
		{http.MethodGet, "/api/v1/rooms/:alias/history/feed"}:                         h.historyView(history.FeedView),
		{http.MethodGet, "/api/v1/rooms/:alias/history/list"}:                         h.historyView(history.ReviewListView),
		{http.MethodGet, "/api/v1/rooms/:alias/history/review"}:                       h.historyView(history.ReviewDataView),
		{http.MethodPost, "/api/v1/rooms/:alias/review-context"}:                      h.postReviewContext,
		{http.MethodPost, "/api/v1/rooms/:alias/history/notes"}:                       h.createReviewNote,
		{http.MethodPatch, "/api/v1/rooms/:alias/history/notes/:id"}:                  h.updateReviewNote,
		{http.MethodGet, "/api/v1/rooms/:alias/history/events"}:                       h.historyView(history.EventsView),
		{http.MethodGet, "/api/v1/rooms/:alias/history/revisions"}:                    h.historyView(history.RevisionsView),
		{http.MethodGet, "/api/v1/rooms/:alias/history/revisions/:revision"}:          h.historyView(history.RevisionView),
		{http.MethodGet, "/api/v1/rooms/:alias/history/diff"}:                         h.historyView(history.DiffView),
		{http.MethodGet, "/api/v1/rooms/:alias/history/analytics"}:                    h.historyView(history.AnalyticsView),
		{http.MethodGet, "/api/v1/rooms/:alias/history/export"}:                       h.exportHistory,
	}
}

func sessionMode(value string) bool { return value == "" || value == cookieMode || value == bearerMode }

func decodeRoomJSON(c *gin.Context, dst any, optional bool) bool {
	return decodeRoomJSONLimit(c, dst, optional, maxRoomBody)
}

func decodeRoomJSONLimit(c *gin.Context, dst any, optional bool, limit int64) bool {
	return decodeRoomJSONUnicode(c, dst, optional, limit, false)
}

func decodeRoomJSONUnicode(c *gin.Context, dst any, optional bool, limit int64, strict bool) bool {
	body := http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	reader := json.NewDecoder(body)
	var raw, extra json.RawMessage
	err := reader.Decode(&raw)
	if errors.Is(err, io.EOF) && optional {
		return true
	}
	trailer := err
	if err == nil {
		trailer = reader.Decode(&extra)
	}
	if err != nil || len(raw) == 0 || raw[0] != '{' || !utf8.Valid(raw) || !errors.Is(trailer, io.EOF) {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](trailer); tooLarge {
			roomError(c, collaboration.ErrBatchTooLarge)
			return false
		}
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Expected one valid JSON object")
		return false
	}
	if strict && !validJSONSurrogates(raw) {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid Unicode string")
		return false
	}
	fields := json.NewDecoder(bytes.NewReader(raw))
	fields.DisallowUnknownFields()
	if err := fields.Decode(dst); err != nil {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid request fields")
		return false
	}
	return true
}

func (h *roomHTTP) create(c *gin.Context) {
	var req room.CreateRequest
	if !decodeRoomJSON(c, &req, true) || !checkMode(c, req.SessionMode) ||
		!h.allowMutation(c, req.SessionMode == bearerMode) {
		return
	}
	if !h.requireProof(c, createAction, "") {
		return
	}
	result, token, err := h.service.Create(c.Request.Context(), req, c.ClientIP())
	if err != nil {
		roomError(c, err)
		return
	}
	requestLog(c).Named("room").Info("room created", zap.String("room_id", result.Room.ID), zap.String("source", "public"))
	if req.SessionMode != bearerMode {
		h.writeSessionCookie(c, result.Room.Alias, token, result.Session.ExpiresAt)
	}
	writeRoomJSON(c, http.StatusCreated, result)
}

func checkMode(c *gin.Context, mode string) bool {
	if !sessionMode(mode) {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Unknown session mode")
		return false
	}
	return true
}

func (h *roomHTTP) join(c *gin.Context) { h.enter(c, false) }

func (h *roomHTTP) exchangeReviewer(c *gin.Context) { h.enter(c, true) }

func (h *roomHTTP) enter(c *gin.Context, reviewer bool) {
	var req room.JoinRequest
	if !decodeRoomJSON(c, &req, !reviewer) || !checkMode(c, req.SessionMode) ||
		!h.allowMutation(c, req.SessionMode == bearerMode) {
		return
	}
	previous := requestCredential(c, req.SessionMode)
	// An explicit reviewer grant uses the personal room identity. The separate
	// administrative review cookie must not shadow it or supply its fixed name.
	if reviewer && !previous.bearer && req.SessionMode != bearerMode {
		previous.raw = ""
		if value, err := c.Cookie(roomCookie); err == nil && len(value) <= maxTokenLength {
			previous.raw = value
		}
	}
	result, token, err := h.service.Enter(c.Request.Context(), c.Param("alias"), previous.raw, c.ClientIP(), req, reviewer)
	if err != nil {
		roomError(c, err)
		return
	}
	if token != "" && req.SessionMode != bearerMode {
		h.writeSessionCookie(c, result.Room.Alias, token, result.Session.ExpiresAt)
	}
	if reviewer && req.SessionMode != bearerMode {
		if _, err := c.Cookie(reviewCookie); err == nil {
			h.writeRoomCookie(c, reviewCookie, result.Room.Alias, "", time.Time{}, true)
		}
	}
	h.examChanged(c.Request.Context(), c.Param("alias"))
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *roomHTTP) setAdmission(c *gin.Context) {
	actor, ok := h.editActor(c, true)
	if !ok {
		return
	}
	var input struct {
		Locked *bool `json:"locked"`
	}
	if !decodeRoomJSON(c, &input, false) {
		return
	}
	if input.Locked == nil {
		roomError(c, collaboration.ErrInvalidRequest)
		return
	}
	if err := h.service.SetAdmission(c.Request.Context(), actor, *input.Locked); err != nil {
		roomError(c, err)
		return
	}
	h.examChanged(c.Request.Context(), c.Param("alias"))
	writeRoomJSON(c, http.StatusOK, input)
}

func (h *roomHTTP) reviewerLink(c *gin.Context) {
	actor := readCredential(c)
	if !h.allowMutation(c, actor.bearer) {
		return
	}
	link, err := h.service.IssueReviewerLink(c.Request.Context(), c.Param("alias"), actor.raw)
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusCreated, link)
}

type sessionReviewStatus struct {
	InterviewStartedAt *time.Time `json:"interview_started_at"`
	ClosedAt           *time.Time `json:"closed_at"`
	ServerNow          time.Time  `json:"server_now"`
	EventSeq           int64      `json:"through_event_seq"`
	ReviewSeq          int64      `json:"through_review_seq"`
}

func (h *roomHTTP) session(c *gin.Context) {
	account, err := h.service.Account(c.Request.Context(), c.Param("alias"), readCredential(c).raw)
	if err != nil {
		roomError(c, err)
		return
	}
	if account.Room.Status == access.ClosedStatus && !account.Session.Rights.CanReview {
		writeRoomJSON(c, http.StatusOK, gin.H{statusKey: access.ClosedStatus})
		return
	}
	if account.Session.Rights.CanReview {
		writeRoomJSON(c, http.StatusOK, struct {
			access.Session
			Review sessionReviewStatus `json:"review_status"`
		}{account.Session, sessionReviewStatus{
			InterviewStartedAt: account.InterviewStartedAt,
			ClosedAt:           account.ClosedAt,
			ServerNow:          time.Now().UTC(),
			EventSeq:           account.Document.EventSeq,
			ReviewSeq:          account.ReviewSeq,
		}})
		return
	}
	writeRoomJSON(c, http.StatusOK, account.Session)
}

func (h *roomHTTP) logout(c *gin.Context) {
	actor := readCredential(c)
	if !h.allowMutation(c, actor.bearer) {
		return
	}
	if err := h.service.Logout(c.Request.Context(), c.Param("alias"), actor.raw); err != nil {
		roomError(c, err)
		return
	}
	if !actor.bearer {
		h.writeRoomCookie(c, actor.cookie, c.Param("alias"), "", time.Unix(0, 0), true)
	}
	c.Status(http.StatusNoContent)
}

func (h *roomHTTP) readAccount(c *gin.Context) (storage.RoomAccess, bool) {
	account, err := h.service.Account(c.Request.Context(), c.Param("alias"), readCredential(c).raw)
	if err != nil {
		roomError(c, err)
		return storage.RoomAccess{}, false
	}
	if account.Room.Status == access.ClosedStatus && !account.Session.Rights.CanReview {
		roomError(c, access.ErrRoomClosed)
		return storage.RoomAccess{}, false
	}
	return account, true
}

func (h *roomHTTP) metadata(c *gin.Context) {
	if account, ok := h.readAccount(c); ok {
		writeRoomJSON(c, http.StatusOK, room.Info(account.Room))
	}
}

func (h *roomHTTP) settings(c *gin.Context) {
	if account, ok := h.readAccount(c); ok {
		policy := settings.ProjectPolicy(account.Policy, account.Session.Rights.CanReview)
		state, err := h.service.Availability(c.Request.Context(), account.Room.Alias)
		if err != nil {
			roomError(c, err)
			return
		}
		if state.ProtocolVersion == collaboration.ClassroomProtocol {
			policy["protocol_version"] = collaboration.ClassroomProtocol
		}
		writeRoomJSON(c, http.StatusOK, policy)
	}
}

func (h *roomHTTP) bootstrap(c *gin.Context) {
	actor := readCredential(c)
	if !h.allowMutation(c, actor.bearer) {
		return
	}
	request := struct {
		Version   int    `json:"protocol_version"`
		BrowserID string `json:"browser_client_id"`
	}{Version: collaboration.LegacyProtocol}
	if !decodeRoomJSON(c, &request, true) {
		return
	}
	bootstrap, err := h.service.BootstrapVersion(c.Request.Context(), c.Param("alias"), actor.raw, request.Version)
	if err != nil {
		roomError(c, err)
		return
	}
	if request.BrowserID != "" && validBrowserID(request.BrowserID) {
		requestLog(c).Named("room").Info("editor instance ready", zap.String("room_id", bootstrap.Room.ID),
			zap.String("browser_client_id", request.BrowserID), zap.String("sync_client_id", bootstrap.ClientID))
	}
	writeRoomJSON(c, http.StatusCreated, struct {
		room.Bootstrap
		SyncMetricsEnabled bool `json:"sync_metrics_enabled,omitempty"`
	}{bootstrap, h.metrics != nil})
}

func writeRoomJSON(c *gin.Context, code int, data any) {
	c.Header("Cache-Control", noStore)
	c.JSON(code, data)
}

func roomError(c *gin.Context, err error) {
	if datasetError(c, err) {
		return
	}
	c.Header("Cache-Control", noStore)
	setRateRetry(c, err)
	status, code, message := roomOutcome(err)
	if status >= http.StatusInternalServerError && c.Request.Context().Err() == nil {
		fields := append(logging.FailureFields(err), zap.Int("status", status), zap.String("code", code))
		requestLog(c).Error("HTTP request failed", fields...)
	}
	if early, ok := errors.AsType[storage.WindowNotStartedError](err); ok {
		writeAPIErrorDetails(c, status, code, message, map[string]any{"opens_at": early.OpensAt})
		return
	}
	writeAPIError(c, status, code, message)
}

func roomOutcome(err error) (int, string, string) {
	if status, code, message := examOutcome(err); status != 0 {
		return status, code, message
	}
	if errors.Is(err, collaboration.ErrUpgradeRequired) {
		return http.StatusConflict, "client_upgrade_required", "Reload this page to update PotamPad"
	}
	if code, status := editError(err); status != 0 {
		return status, code, http.StatusText(status)
	}
	switch {
	case errors.Is(err, presence.ErrFull), errors.Is(err, presence.ErrExpired):
		return presenceOutcome(err)
	case errors.Is(err, storage.ErrExecutionForbidden):
		return http.StatusForbidden, "execution_unavailable", "Code execution is unavailable"
	case errors.Is(err, storage.ErrExecutionOutput):
		return http.StatusRequestEntityTooLarge, "execution_output_too_large", "Run output is too large"
	case errors.Is(err, storage.ErrRunNotFound):
		return http.StatusNotFound, "execution_run_not_found", "Run does not exist"
	case errors.As(err, new(storage.ExecutionRateError)):
		return http.StatusTooManyRequests, "execution_rate_limited", "Wait before starting another run"
	case errors.Is(err, storage.ErrNoteNotFound):
		return http.StatusNotFound, "note_not_found", "Review note does not exist"
	case errors.Is(err, storage.ErrNoteConflict):
		return http.StatusConflict, "note_version_conflict", "Review note has changed"
	case errors.Is(err, storage.ErrRevisionNotFound):
		return http.StatusNotFound, "revision_not_found", "Revision not found"
	case errors.Is(err, storage.ErrRoomNotFound):
		return http.StatusNotFound, "room_not_found", "Room was not found"
	case errors.Is(err, access.ErrSessionRequired):
		return http.StatusUnauthorized, "session_required", "A valid room session is required"
	case errors.Is(err, access.ErrInvalidReviewer):
		return http.StatusUnauthorized, "invalid_reviewer_secret", "Reviewer secret is invalid"
	case errors.Is(err, access.ErrReviewerRequired):
		return http.StatusForbidden, "reviewer_required", "A reviewer session is required"
	case errors.Is(err, access.ErrAdmissionLocked):
		return http.StatusForbidden, "room_admission_locked", "This room is closed to new participants"
	case errors.Is(err, access.ErrRoomClosed):
		return http.StatusGone, "room_closed", "Room is closed"
	case errors.Is(err, access.ErrClientForbidden):
		return http.StatusForbidden, "client_forbidden", "Editor client belongs to another participant"
	default:
		return roomEntryOutcome(err)
	}
}

func roomEntryOutcome(err error) (int, string, string) {
	switch {
	case errors.Is(err, room.ErrPublicCreationDisabled):
		return http.StatusForbidden, "public_creation_disabled", "Public room creation is disabled"
	case errors.Is(err, room.ErrRateLimited):
		return http.StatusTooManyRequests, "rate_limited", "Too many room requests"
	case errors.Is(err, alias.ErrInvalidAlias):
		return http.StatusBadRequest, "invalid_alias", "Invalid room alias"
	case errors.Is(err, access.ErrDisplayNameRequired):
		return http.StatusBadRequest, "display_name_required", "Enter a display name"
	case errors.Is(err, room.ErrInvalidName):
		return http.StatusBadRequest, invalidRequestCode, "Invalid display name"
	case errors.Is(err, storage.ErrInvalidRoom):
		return http.StatusBadRequest, invalidRequestCode, "Invalid room properties"
	case errors.Is(err, storage.ErrAliasTaken):
		return http.StatusConflict, "alias_taken", "Room alias is already taken"
	default:
		return http.StatusServiceUnavailable, "storage_unavailable", "Room service is unavailable"
	}
}

func examOutcome(err error) (int, string, string) {
	if errors.Is(err, storage.ErrAdmissionFull) {
		return http.StatusConflict, "admission_full", "Room admission limit reached; ask the reviewer to reset a lost session"
	}
	if errors.Is(err, storage.ErrAdmissionNotFound) {
		return http.StatusNotFound, "admission_not_found", "Admission was not found"
	}
	if errors.As(err, new(storage.WindowNotStartedError)) {
		return http.StatusConflict, "window_not_started", "Room has not opened yet"
	}
	return 0, "", ""
}

func setRateRetry(c *gin.Context, err error) {
	if rate, ok := errors.AsType[protection.RateError](err); ok {
		c.Header("Retry-After", strconv.FormatInt(protection.RetrySeconds(rate.RetryAfter), 10))
	}
}
