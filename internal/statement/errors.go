package statement

import (
	"errors"
	"time"
)

var (
	// ErrNotFound covers both "does not exist" and "belongs to someone else".
	ErrNotFound             = errors.New("statement not found")
	ErrAccountNotFound      = errors.New("account not found")
	ErrNotReady             = errors.New("statement not ready")
	ErrIdempotencyKeyReused = errors.New("idempotency key reused with a different request")
)

// ValidationError is a request problem that is safe to show to the caller.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return e.Field + " " + e.Message }

// GoneError means the statement existed but can no longer be downloaded.
type GoneError struct{ Reason string }

func (e *GoneError) Error() string { return e.Reason }

// RateLimitError means the caller has requested too many new statements.
type RateLimitError struct{ RetryAfter time.Duration }

func (e *RateLimitError) Error() string { return "statement request limit reached" }
