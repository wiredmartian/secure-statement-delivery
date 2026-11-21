package auth

import (
	"errors"
	"time"
)

var (
	ErrEmailTaken             = errors.New("email already registered")
	ErrInvalidCredentials     = errors.New("invalid credentials")
	ErrInvalidRefreshToken    = errors.New("invalid refresh token")
	ErrInvalidCurrentPassword = errors.New("current password is incorrect")

	errUserNotFound = errors.New("user not found")
)

// LockedError is returned while an account is locked after repeated failed logins.
type LockedError struct{ Until time.Time }

func (e *LockedError) Error() string { return "account temporarily locked" }

// PasswordPolicyError explains why a new password was rejected. Reason is safe
// to show to the user.
type PasswordPolicyError struct{ Reason string }

func (e *PasswordPolicyError) Error() string { return "password rejected: " + e.Reason }
