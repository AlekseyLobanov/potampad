package transport

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
)

const (
	groupReviewPath      = "/api/v1/group-review/:link_id"
	adminGroupReviewPath = "/api/v1/admin/groups/:group_id"
	groupReviewCookie    = "potampad_group_review"
)

func groupReviewHistoryViews() map[string]history.View {
	return map[string]history.View{
		"events": history.EventsView, "groups": history.GroupsView, "revisions": history.RevisionsView, "revisions/:revision": history.RevisionView, "diff": history.DiffView, "analytics": history.AnalyticsView, "feed": history.FeedView, "list": history.ReviewListView, "review": history.ReviewDataView,
	}
}

func groupReviewRoutes() []route {
	const linkRoutes = 11
	const roomRoutes = 8
	result := make([]route, 0, linkRoutes+(roomRoutes+len(groupReviewHistoryViews()))*2)
	result = append(result, []route{{http.MethodPost, adminGroupReviewPath + "/review-links"}, {http.MethodGet, adminGroupReviewPath + "/review-links"}, {http.MethodDelete, adminGroupReviewPath + "/review-links/:link_id"}, {http.MethodPost, groupReviewPath + "/session"}, {http.MethodDelete, groupReviewPath + "/session"}, {http.MethodGet, adminGroupReviewPath + "/analytics-cache"}}...)
	result = append(result, route{http.MethodPost, adminGroupReviewPath + "/review-actions"}, route{http.MethodGet, adminGroupReviewPath + "/review-actions/:operation_id"}, route{http.MethodGet, adminGroupReviewPath + "/room-links"}, route{http.MethodPost, groupReviewPath + "/actions"}, route{http.MethodGet, groupReviewPath + "/actions/:operation_id"})
	for _, base := range []string{groupReviewPath, adminGroupReviewPath} {
		room := base + "/rooms/:room_id"
		result = append(result, route{http.MethodGet, base + "/overview"}, route{http.MethodGet, room}, route{http.MethodPatch, room + "/metadata"}, route{http.MethodPatch, room + "/limits"}, route{http.MethodPost, room + "/close"}, route{http.MethodGet, room + "/admissions"}, route{http.MethodGet, room + "/history/at-time"}, route{http.MethodDelete, room + "/admissions/:participant_id"})
		for name := range groupReviewHistoryViews() {
			result = append(result, route{http.MethodGet, room + "/history/" + name})
		}
	}
	return result
}

func (h *adminHTTP) groupReviewHandlers() map[route]gin.HandlerFunc {
	handlers := make(map[route]gin.HandlerFunc)
	for _, r := range groupReviewRoutes() {
		handlers[r] = h.groupReviewHandler
	}
	return handlers
}

func (h *adminHTTP) groupReviewHandler(c *gin.Context) {
	c.Header("Cache-Control", noStore)
	c.Header("Referrer-Policy", "no-referrer")
	repo := h.admin.GroupReviewRepository()
	path := c.FullPath()
	mutation := c.Request.Method != http.MethodGet
	adminRoute := strings.HasPrefix(path, adminGroupReviewPath)
	linkID := c.Param("link_id")
	var scope storage.GroupReviewScope
	if adminRoute {
		if _, _, ok := h.authenticate(c, mutation); !ok {
			return
		}
		scope.GroupID = c.Param("group_id")
	} else {
		if c.GetHeader("Authorization") != "" {
			roomError(c, access.ErrSessionRequired)
			return
		}
		if mutation && !h.allowMutation(c, false) {
			return
		}
		raw, _ := c.Cookie(groupReviewCookie)
		scope.Credential = &storage.GroupReviewCredential{LinkID: linkID, Token: access.Hash(raw)}
	}
	switch path {
	case adminGroupReviewPath + "/review-actions", groupReviewPath + "/actions", adminGroupReviewPath + "/review-actions/:operation_id", groupReviewPath + "/actions/:operation_id":
		h.dispatchGroupReviewAction(c, scope, repo)
	default:
		h.dispatchGroupReview(c, scope, repo)
	}
}

func (h *adminHTTP) dispatchGroupReview(c *gin.Context, scope storage.GroupReviewScope, repo *storage.Rooms) {
	path := c.FullPath()
	linkID := c.Param("link_id")
	ctx := c.Request.Context()
	var value any
	var err error
	status := http.StatusOK
	switch {
	case path == adminGroupReviewPath+"/review-links" && c.Request.Method == http.MethodPost:
		var input storage.GroupReviewLinkInput
		if !decodeRoomJSONUnicode(c, &input, false, maxRoomBody, true) {
			return
		}
		var link storage.GroupReviewLink
		var secret string
		link, secret, err = repo.CreateGroupReviewLink(ctx, scope.GroupID, input)
		value = struct {
			storage.GroupReviewLink
			URL string `json:"url"`
		}{link, "/group-review/" + link.ID + "#key=" + secret}
		status = http.StatusCreated
	case path == adminGroupReviewPath+"/review-links":
		value, err = repo.ListGroupReviewLinks(ctx, scope.GroupID)
	case path == adminGroupReviewPath+"/review-links/:link_id":
		err = repo.RevokeGroupReviewLink(ctx, scope.GroupID, linkID)
		value = gin.H{"revoked": true}
	case path == adminGroupReviewPath+"/room-links":
		value, err = repo.GetGroupReviewRoomLinks(ctx, scope.GroupID)
	case path == adminGroupReviewPath+"/analytics-cache":
		value = repo.AnalyticsCacheStats()
	case path == groupReviewPath+"/session" && c.Request.Method == http.MethodPost:
		if decision := h.service.Limiter().Allow("reviewer", c.ClientIP(), time.Now()); !decision.Allowed {
			roomError(c, decision.Err())
			return
		}
		var input struct {
			Key string `json:"key"`
		}
		if !decodeRoomJSONUnicode(c, &input, false, maxRoomBody, true) {
			return
		}
		var session storage.GroupReviewSession
		var token string
		session, token, err = repo.ExchangeGroupReviewLink(ctx, linkID, input.Key)
		if err == nil {
			h.writeCookie(c, groupReviewCookie, "/api/v1/group-review/"+linkID, token, session.ExpiresAt, false)
		}
		value = session
	case path == groupReviewPath+"/session":
		err = repo.LogoutGroupReview(ctx, *scope.Credential)
		if err == nil {
			h.writeCookie(c, groupReviewCookie, "/api/v1/group-review/"+linkID, "", time.Unix(0, 0), true)
		}
		value = gin.H{"logged_out": true}
	default:
		h.dispatchGroupReviewRoom(c, scope, repo)
		return
	}

	if err != nil {
		if !classroomError(c, err) {
			roomError(c, err)
		}
		return
	}
	writeRoomJSON(c, status, value)
}

func (h *adminHTTP) dispatchGroupReviewRoom(c *gin.Context, scope storage.GroupReviewScope, repo *storage.Rooms) {
	path := c.FullPath()
	ctx := c.Request.Context()
	var value any
	var err error
	switch {
	case strings.HasSuffix(path, "/overview"):
		var result storage.GroupReviewOverview
		result, err = reviewOverviewPage(c, repo, scope)
		value = result
	case strings.HasSuffix(path, "/history/at-time"):
		at, parseErr := time.Parse(time.RFC3339Nano, c.Query("at"))
		if parseErr != nil {
			writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid event timestamp")
			return
		}
		through, parseErr := optionalHistoryNumber(c, "through_event_seq")
		if parseErr != nil {
			roomError(c, parseErr)
			return
		}
		value, err = repo.GroupReviewRevisionAtTime(ctx, scope, c.Param("room_id"), through, at)
	case strings.Contains(path, "/history/"):
		_, name, _ := strings.Cut(path, "/history/")
		view, ok := groupReviewHistoryViews()[name]
		if !ok {
			c.Status(http.StatusNotFound)
			return
		}
		var query history.Query
		query, err = parseHistoryQuery(c, view)
		if err == nil {
			value, err = repo.GroupReviewHistory(ctx, scope, c.Param("room_id"), query)
		}
	case strings.HasSuffix(path, "/metadata") || strings.HasSuffix(path, "/limits"):
		var input groupReviewPatchRequest
		if !decodeRoomJSONUnicode(c, &input, false, maxRoomBody, true) || !input.valid(c) {
			return
		}
		value, err = repo.PatchGroupReviewRoom(ctx, scope, c.Param("room_id"), input.groupPatch())
	case strings.HasSuffix(path, "/close"):
		value, err = repo.CloseGroupReviewRoom(ctx, scope, c.Param("room_id"))
	case strings.HasSuffix(path, "/admissions/:participant_id"):
		err = repo.RevokeGroupReviewAdmission(ctx, scope, c.Param("room_id"), c.Param("participant_id"))
		value = gin.H{"revoked": true}
	case strings.HasSuffix(path, "/admissions"):
		page, ok := classroomPage(c)
		if !ok {
			return
		}
		value, err = groupReviewAdmissionPage(c, repo, scope, page)
	default:
		value, err = repo.GetGroupReviewRoomWindow(ctx, scope, c.Param("room_id"), c.Query("window"))
	}
	if err != nil {
		if !classroomError(c, err) {
			roomError(c, err)
		}
		return
	}
	writeRoomJSON(c, http.StatusOK, value)
}

func reviewOverviewPage(c *gin.Context, repo *storage.Rooms, scope storage.GroupReviewScope) (storage.GroupReviewOverview, error) {
	p := storage.GroupReviewPage{Window: c.Query("window"), Sort: c.Query("sort"), Direction: c.Query("direction"), Search: c.Query("search"), Filter: c.Query("filter"), Cursor: c.Query("cursor"), Order: c.Query("order")}
	if raw, ok := c.GetQuery("limit"); ok {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			return storage.GroupReviewOverview{}, collaboration.ErrInvalidRequest
		}
		p.Limit = limit
	}
	if p.Limit > 0 {
		result, err := repo.ReviewGroupPage(c.Request.Context(), scope, p)
		if err != nil {
			return result, fmt.Errorf("read group review page: %w", err)
		}
		return result, nil
	}
	if p.Order != "" {
		return storage.GroupReviewOverview{}, collaboration.ErrInvalidRequest
	}
	result, err := repo.ReviewGroupOverview(c.Request.Context(), scope, p.Window)
	if err != nil {
		return result, fmt.Errorf("read group review overview: %w", err)
	}
	if p.Sort == "" && p.Direction == "" && p.Search == "" && p.Filter == "" && p.Cursor == "" {
		return result, nil
	}
	if err := result.Page(p); err != nil {
		return result, fmt.Errorf("page group review: %w", err)
	}
	return result, nil
}

func groupReviewAdmissionPage(c *gin.Context, repo *storage.Rooms, scope storage.GroupReviewScope, page storage.ClassroomPage) (gin.H, error) {
	items, err := repo.GroupReviewAdmissions(c.Request.Context(), scope, c.Param("room_id"), page)
	if err != nil {
		return nil, fmt.Errorf("list group review admissions: %w", err)
	}
	return admissionPagePayload(items, page), nil
}
