package auth

import (
	"time"

	"github.com/google/uuid"
)

type user struct {
	ID               uuid.UUID
	Email            string
	PasswordHash     string
	FullName         string
	EmailVerified    bool
	FailedLoginCount int
	LockedUntil      *time.Time
	CreatedAt        time.Time
}

type refreshToken struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	FamilyID  uuid.UUID
	ExpiresAt time.Time
	RevokedAt *time.Time
}

// TokenPair is what a successful login or refresh returns.
type TokenPair struct {
	AccessToken           string
	AccessTokenExpiresAt  time.Time
	RefreshToken          string
	RefreshTokenExpiresAt time.Time
}

// RequestMeta is client information recorded with security events.
type RequestMeta struct {
	IP        string
	UserAgent string
}

type eventType string

const (
	eventLoginSucceeded    eventType = "login_succeeded"
	eventLoginFailed       eventType = "login_failed"
	eventAccountLocked     eventType = "account_locked"
	eventLogout            eventType = "logout"
	eventPasswordChanged   eventType = "password_changed"
	eventRefreshTokenReuse eventType = "refresh_token_reuse"
)
