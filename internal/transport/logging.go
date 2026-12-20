package transport

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"syscall"

	"github.com/AlekseyLobanov/potampad/logging"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	requestLogKey = "requestLogger"
	requestIDKey  = "requestID"
)

func requestID(c *gin.Context) string {
	if id := c.GetString(requestIDKey); id != "" {
		return id
	}
	id := rand.Text()
	c.Set(requestIDKey, id)
	if !c.Writer.Written() {
		c.Header(requestIDHeader, id)
	}
	return id
}

func requestLog(c *gin.Context) *zap.Logger {
	id := requestID(c)
	value, _ := c.Get(requestLogKey)
	if logger, ok := value.(*zap.Logger); ok {
		return logger.With(zap.String("request_id", id), zap.String("route", c.FullPath()),
			zap.String("method", c.Request.Method), zap.String("client_ip", c.ClientIP()))
	}
	return zap.NewNop()
}

func recoverRequests(logger *zap.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(requestLogKey, logger)
		requestID(c)
		defer func() {
			if value := recover(); value != nil {
				if err, ok := value.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(http.ErrAbortHandler)
				}
				committed := c.Writer.Written()
				status := http.StatusInternalServerError
				if committed {
					status = c.Writer.Status()
				}
				requestLog(c).Error("HTTP handler panicked", zap.Bool("response_committed", committed),
					zap.Int("status", status), zap.String("code", "internal_error"), zap.Stack("stacktrace"))
				if committed {
					panic(http.ErrAbortHandler)
				}
				writeAPIError(c, http.StatusInternalServerError, "internal_error", "Internal server error")
			}
		}()
		c.Next()
	}
}

func logStreamFailure(logger *zap.Logger, stage string, err error) {
	fields := append(logging.FailureFields(err), zap.String("stage", stage))
	logger.Warn("stream interrupted", fields...)
}

func logStreamIOFailure(logger *zap.Logger, stage string, err error) {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, net.ErrClosed),
		errors.Is(err, syscall.EPIPE), errors.Is(err, syscall.ECONNRESET):
		return
	default:
		logStreamFailure(logger, stage, err)
	}
}
