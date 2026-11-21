package middleware

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
)

// Logger writes one structured line per request. It logs the route template
// (e.g. /api/v1/statements/:id), never the raw URL or query string, so tokens
// and presigned URLs cannot leak into logs.
func Logger(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		status := c.Writer.Status()
		attrs := []any{
			"request_id", httpx.RequestID(c),
			"method", c.Request.Method,
			"route", route,
			"status", status,
			"duration_ms", time.Since(start).Milliseconds(),
			"client_ip", c.ClientIP(),
		}
		if len(c.Errors) > 0 {
			attrs = append(attrs, "error", c.Errors.String())
		}
		level := slog.LevelInfo
		if status >= http.StatusInternalServerError {
			level = slog.LevelError
		}
		log.Log(c.Request.Context(), level, "request", attrs...)
	}
}

// Recovery turns panics into the standard 500 error body and logs the stack.
func Recovery(log *slog.Logger) gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, rec any) {
		log.ErrorContext(c.Request.Context(), "panic recovered",
			"request_id", httpx.RequestID(c),
			"panic", fmt.Sprint(rec),
			"stack", string(debug.Stack()),
		)
		httpx.Error(c, http.StatusInternalServerError, httpx.CodeInternal, "an unexpected error occurred")
	})
}
