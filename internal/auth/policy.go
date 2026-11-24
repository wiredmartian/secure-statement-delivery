package auth

import (
	"strings"
	"unicode/utf8"
)

const (
	minPasswordLength = 12
	maxPasswordLength = 128
	minDistinctRunes  = 4
)

// validatePassword applies the password policy: length 12 to 128 characters,
// not trivially repetitive, and not built from the user's email address.
// Composition rules (digits, symbols) are deliberately not required, in line
// with NIST SP 800-63B.
func validatePassword(password, email string) error {
	n := utf8.RuneCountInString(password)
	if n < minPasswordLength {
		return &PasswordPolicyError{Reason: "password must be at least 12 characters"}
	}
	if n > maxPasswordLength {
		return &PasswordPolicyError{Reason: "password must be at most 128 characters"}
	}

	lower := strings.ToLower(password)
	distinct := make(map[rune]struct{})
	for _, r := range lower {
		distinct[r] = struct{}{}
	}
	if len(distinct) < minDistinctRunes {
		return &PasswordPolicyError{Reason: "password is too repetitive"}
	}

	if local, _, ok := strings.Cut(strings.ToLower(email), "@"); ok && len(local) >= 4 && strings.Contains(lower, local) {
		return &PasswordPolicyError{Reason: "password must not contain your email address"}
	}
	return nil
}
