package statement

import (
	"time"

	"github.com/google/uuid"
)

const (
	StatusPending    = "pending"
	StatusProcessing = "processing"
	StatusReady      = "ready"
	StatusFailed     = "failed"
	StatusExpired    = "expired"
)

// Statement is a row of the statements table. Status is the effective status:
// a ready statement past its expiry reads as expired.
type Statement struct {
	ID                     uuid.UUID
	AccountID              uuid.UUID
	UserID                 uuid.UUID
	StartDate              time.Time
	EndDate                time.Time
	Status                 string
	S3Key                  *string
	FileSize               *int64
	IdempotencyKey         *string
	ErrorMessage           *string
	SourceMaxTransactionID *int64
	CreatedAt              time.Time
	CompletedAt            *time.Time
	ExpiresAt              *time.Time
	DeletedAt              *time.Time
}

// InFlight reports whether generation has not finished yet.
func (s Statement) InFlight() bool {
	return s.Status == StatusPending || s.Status == StatusProcessing
}
