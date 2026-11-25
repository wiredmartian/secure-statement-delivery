package auth

import (
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wiredmartian/secure-statement-delivery/internal/database/dbtest"
)

const testPassword = "a-long-memorable-passphrase"

var meta = RequestMeta{IP: "198.51.100.4", UserAgent: "test-agent"}

func newTestService(t *testing.T) (*Service, *pgxpool.Pool) {
	t.Helper()
	pool := dbtest.New(t)
	tokens := NewTokenIssuer(testKey, "test-issuer", 15*time.Minute)
	return NewService(pool, tokens, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil))), pool
}

func register(t *testing.T, svc *Service, email string) {
	t.Helper()
	if _, err := svc.Register(t.Context(), email, testPassword, "Test User"); err != nil {
		t.Fatalf("register %s: %v", email, err)
	}
}

func login(t *testing.T, svc *Service, email string) TokenPair {
	t.Helper()
	pair, err := svc.Login(t.Context(), email, testPassword, meta)
	if err != nil {
		t.Fatalf("login %s: %v", email, err)
	}
	return pair
}

func principal(t *testing.T, svc *Service, pair TokenPair) Principal {
	t.Helper()
	p, err := svc.tokens.Parse(pair.AccessToken)
	if err != nil {
		t.Fatalf("parse access token: %v", err)
	}
	return p
}

func eventCount(t *testing.T, pool *pgxpool.Pool, eventType string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM security_events WHERE event_type = $1`, eventType).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRegister(t *testing.T) {
	svc, _ := newTestService(t)
	register(t, svc, "  Sam@Example.com ")

	// Emails are compared case-insensitively, after trimming.
	if _, err := svc.Register(t.Context(), "sam@example.COM", testPassword, "Someone Else"); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("duplicate email: got %v, want ErrEmailTaken", err)
	}
	var policy *PasswordPolicyError
	if _, err := svc.Register(t.Context(), "short@example.com", "too-short", "Short"); !errors.As(err, &policy) {
		t.Fatalf("weak password: got %v, want PasswordPolicyError", err)
	}
	login(t, svc, "SAM@example.com")
}

func TestLoginRejectsWrongPasswordAndUnknownEmailAlike(t *testing.T) {
	svc, _ := newTestService(t)
	register(t, svc, "sam@example.com")

	if _, err := svc.Login(t.Context(), "sam@example.com", "not-the-password", meta); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("wrong password: got %v, want ErrInvalidCredentials", err)
	}
	if _, err := svc.Login(t.Context(), "nobody@example.com", testPassword, meta); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("unknown email: got %v, want ErrInvalidCredentials", err)
	}
}

func TestLoginLocksAccountAfterRepeatedFailures(t *testing.T) {
	svc, pool := newTestService(t)
	register(t, svc, "sam@example.com")

	for i := 1; i < maxFailedLogins; i++ {
		if _, err := svc.Login(t.Context(), "sam@example.com", "wrong-password", meta); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("failure %d: got %v", i, err)
		}
	}
	var locked *LockedError
	if _, err := svc.Login(t.Context(), "sam@example.com", "wrong-password", meta); !errors.As(err, &locked) {
		t.Fatalf("failure %d: got %v, want LockedError", maxFailedLogins, err)
	}
	if d := time.Until(locked.Until); d < lockoutDuration-time.Minute || d > lockoutDuration {
		t.Fatalf("locked for %v, want about %v", d, lockoutDuration)
	}
	// Even the right password is refused while locked.
	if _, err := svc.Login(t.Context(), "sam@example.com", testPassword, meta); !errors.As(err, &locked) {
		t.Fatalf("correct password while locked: got %v, want LockedError", err)
	}
	if n := eventCount(t, pool, "account_locked"); n != 1 {
		t.Fatalf("account_locked events = %d, want 1", n)
	}
}

func TestSuccessfulLoginResetsFailureCount(t *testing.T) {
	svc, _ := newTestService(t)
	register(t, svc, "sam@example.com")

	for range maxFailedLogins - 1 {
		_, _ = svc.Login(t.Context(), "sam@example.com", "wrong-password", meta)
	}
	login(t, svc, "sam@example.com")
	// The count starts again, so one more failure does not lock the account.
	if _, err := svc.Login(t.Context(), "sam@example.com", "wrong-password", meta); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("got %v, want ErrInvalidCredentials", err)
	}
}

func TestRefreshRotatesTokens(t *testing.T) {
	svc, _ := newTestService(t)
	register(t, svc, "sam@example.com")
	first := login(t, svc, "sam@example.com")

	second, err := svc.Refresh(t.Context(), first.RefreshToken, meta)
	if err != nil {
		t.Fatal(err)
	}
	if second.RefreshToken == first.RefreshToken {
		t.Fatal("refresh returned the same refresh token")
	}
	if principal(t, svc, second).SessionID != principal(t, svc, first).SessionID {
		t.Fatal("refresh started a new session instead of continuing it")
	}
	if _, err := svc.Refresh(t.Context(), second.RefreshToken, meta); err != nil {
		t.Fatalf("refreshing the new token: %v", err)
	}
	if _, err := svc.Refresh(t.Context(), "not-a-token", meta); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Fatalf("unknown token: got %v", err)
	}
}

func TestRefreshTokenReuseRevokesSession(t *testing.T) {
	svc, pool := newTestService(t)
	register(t, svc, "sam@example.com")
	stolen := login(t, svc, "sam@example.com")

	rotated, err := svc.Refresh(t.Context(), stolen.RefreshToken, meta)
	if err != nil {
		t.Fatal(err)
	}
	// The old token is presented again: treated as theft.
	if _, err := svc.Refresh(t.Context(), stolen.RefreshToken, meta); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Fatalf("reused token: got %v, want ErrInvalidRefreshToken", err)
	}
	// The whole session is gone, including the legitimate newer token.
	if _, err := svc.Refresh(t.Context(), rotated.RefreshToken, meta); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Fatalf("token from the revoked session: got %v, want ErrInvalidRefreshToken", err)
	}
	if n := eventCount(t, pool, "refresh_token_reuse"); n != 1 {
		t.Fatalf("refresh_token_reuse events = %d, want 1", n)
	}
}

func TestLogoutEndsOnlyThatSession(t *testing.T) {
	svc, _ := newTestService(t)
	register(t, svc, "sam@example.com")
	laptop := login(t, svc, "sam@example.com")
	phone := login(t, svc, "sam@example.com")

	if err := svc.Logout(t.Context(), principal(t, svc, laptop), meta); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refresh(t.Context(), laptop.RefreshToken, meta); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Fatalf("logged-out session: got %v", err)
	}
	if _, err := svc.Refresh(t.Context(), phone.RefreshToken, meta); err != nil {
		t.Fatalf("other session: %v", err)
	}
}

func TestChangePasswordKeepsCurrentSessionOnly(t *testing.T) {
	svc, _ := newTestService(t)
	register(t, svc, "sam@example.com")
	current := login(t, svc, "sam@example.com")
	other := login(t, svc, "sam@example.com")
	p := principal(t, svc, current)
	const newPassword = "another-long-passphrase-43"

	if err := svc.ChangePassword(t.Context(), p, "wrong-current", newPassword, meta); !errors.Is(err, ErrInvalidCurrentPassword) {
		t.Fatalf("wrong current password: got %v", err)
	}
	var policy *PasswordPolicyError
	if err := svc.ChangePassword(t.Context(), p, testPassword, testPassword, meta); !errors.As(err, &policy) {
		t.Fatalf("unchanged password: got %v, want PasswordPolicyError", err)
	}
	if err := svc.ChangePassword(t.Context(), p, testPassword, newPassword, meta); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Refresh(t.Context(), other.RefreshToken, meta); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Fatalf("other session survived the password change: %v", err)
	}
	if _, err := svc.Refresh(t.Context(), current.RefreshToken, meta); err != nil {
		t.Fatalf("current session was ended: %v", err)
	}
	if _, err := svc.Login(t.Context(), "sam@example.com", newPassword, meta); err != nil {
		t.Fatalf("login with the new password: %v", err)
	}
}
