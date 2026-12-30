package transport

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
)

func (h *adminHTTP) getHealth(c *gin.Context) {
	c.Header("Cache-Control", noStore)
	if _, _, ok := h.authenticate(c, false); !ok {
		return
	}
	if h.diagnostic == nil {
		c.Status(http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), readinessTimeout)
	defer cancel()
	c.JSON(http.StatusOK, h.diagnostic.Snapshot(ctx))
}
