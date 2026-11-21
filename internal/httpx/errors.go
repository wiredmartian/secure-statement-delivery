// Package httpx holds shared HTTP helpers: the consistent error shape,
// request binding/validation and pagination cursors.
package httpx

// ErrorResponse is the single error shape returned by every endpoint.
type ErrorResponse struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}
