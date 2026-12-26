package transport

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// admissionMiddleware applies a generous coarse IP budget before JSON decoding
// or database authentication. Verified identity budgets remain separate.
func (h *roomHTTP) admissionMiddleware(c *gin.Context) {
	path := c.FullPath()
	scope := ""
	switch {
	case isManagementPath(c.Request.URL.Path) && c.GetHeader("Authorization") != "":
		scope = "api_auth"
	case c.Request.Method == http.MethodPost && path == roomsPath:
		scope = createAction
	case strings.HasSuffix(path, "/join"):
		scope = "join"
	case reviewerAdmissionPath(path):
		scope = "reviewer"
	case strings.HasSuffix(path, "/reviewer-links"):
		scope = "reviewer_link"
	case c.Request.Method == http.MethodPost && path == adminSessionPath:
		scope = "admin_login"
	case strings.HasSuffix(path, "/sync-metrics") || strings.HasSuffix(path, "/review-context"):
		scope = "telemetry"
	case strings.Contains(path, "/runs") || strings.HasSuffix(path, "/execution/settings"):
		scope = "execution"
		if strings.HasSuffix(path, "/finish") || strings.HasSuffix(path, "/stop") {
			scope = "execution_terminal"
		}
	case path == challengePath || path == roomChallengePath:
		scope = "challenge"
	}
	if scope != "" {
		if decision := h.service.Limiter().Allow("coarse:"+scope, c.ClientIP(), time.Now()); !decision.Allowed {
			roomError(c, decision.Err())
			return
		}
	}
	c.Next()
}

func reviewerAdmissionPath(path string) bool {
	return strings.HasSuffix(path, "/reviewer") || path == taskPreviewPath || path == taskPreviewPath+"/files/:filename"
}
