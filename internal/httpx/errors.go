// Package httpx holds shared HTTP helpers: the consistent error shape,
// strict JSON binding and the date type used in responses.
package httpx

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// RequestIDKey is the gin context key holding the request ID.
const RequestIDKey = "request_id"

// Error codes shared across packages. Domain packages define their own as well.
const (
	CodeValidation           = "validation_failed"
	CodeInvalidJSON          = "invalid_json"
	CodeUnsupportedMediaType = "unsupported_media_type"
	CodeBodyTooLarge         = "body_too_large"
	CodeUnauthorized         = "unauthorized"
	CodeNotFound             = "not_found"
	CodeMethodNotAllowed     = "method_not_allowed"
	CodeRateLimited          = "rate_limited"
	CodeInternal             = "internal_error"
)

// ErrorResponse is the single error shape returned by every endpoint.
type ErrorResponse struct {
	Code      string       `json:"code"`
	Message   string       `json:"message"`
	RequestID string       `json:"request_id"`
	Details   []FieldError `json:"details,omitempty"`
}

// FieldError describes one invalid field in a request body.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func RequestID(c *gin.Context) string { return c.GetString(RequestIDKey) }

// Error writes the standard error body and aborts the handler chain.
func Error(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, ErrorResponse{Code: code, Message: message, RequestID: RequestID(c)})
}

func ValidationError(c *gin.Context, details []FieldError) {
	c.AbortWithStatusJSON(http.StatusBadRequest, ErrorResponse{
		Code:      CodeValidation,
		Message:   "request validation failed",
		RequestID: RequestID(c),
		Details:   details,
	})
}

// InternalError responds with a generic 500 and attaches err to the context so
// the request logger records it. The error text is never sent to the client.
func InternalError(c *gin.Context, err error) {
	_ = c.Error(err)
	Error(c, http.StatusInternalServerError, CodeInternal, "an unexpected error occurred")
}
