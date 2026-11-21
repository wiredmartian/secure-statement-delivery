package auth

import (
	"errors"
	"strings"
	"testing"
)

func TestValidatePassword(t *testing.T) {
	tests := []struct {
		name     string
		password string
		email    string
		wantErr  bool
	}{
		{"long passphrase", "purple tractor sings loudly", "jo@example.com", false},
		{"exactly 12", "k9#mPq2!xZ4w", "jo@example.com", false},
		{"unicode counted as characters", "ñandú-ñandú-ñ", "jo@example.com", false},
		{"too short", "Short1!", "jo@example.com", true},
		{"11 characters", "abcdefghij1", "jo@example.com", true},
		{"too long", strings.Repeat("ab", 65), "jo@example.com", true},
		{"repetitive", "abababababab", "jo@example.com", true},
		{"contains email local part", "my-solomon-secret", "solomon@example.com", true},
		{"short local part not checked", "jojojo-tractor", "jo@example.com", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidatePassword(tt.password, tt.email)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidatePassword(%q) err=%v, wantErr=%v", tt.password, err, tt.wantErr)
			}
			var pe *PasswordPolicyError
			if err != nil && !errors.As(err, &pe) {
				t.Fatalf("expected *PasswordPolicyError, got %T", err)
			}
		})
	}
}
