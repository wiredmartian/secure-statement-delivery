package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wiredmartian/secure-statement-delivery/internal/database"
)

type repository struct{ db database.DBTX }

func newRepository(db database.DBTX) *repository { return &repository{db: db} }

const userColumns = `id, email, password_hash, full_name, email_verified, failed_login_count, locked_until, created_at`

func scanUser(row pgx.Row) (user, error) {
	var u user
	err := row.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.FullName, &u.EmailVerified,
		&u.FailedLoginCount, &u.LockedUntil, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return user{}, errUserNotFound
	}
	if err != nil {
		return user{}, fmt.Errorf("scan user: %w", err)
	}
	return u, nil
}

func (r *repository) createUser(ctx context.Context, email, passwordHash, fullName string) (uuid.UUID, error) {
	var id uuid.UUID
	err := r.db.QueryRow(ctx,
		`INSERT INTO users (email, password_hash, full_name) VALUES ($1, $2, $3) RETURNING id`,
		email, passwordHash, fullName).Scan(&id)
	if database.IsUniqueViolation(err) {
		return uuid.Nil, ErrEmailTaken
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("insert user: %w", err)
	}
	return id, nil
}

func (r *repository) userByEmail(ctx context.Context, email string) (user, error) {
	return scanUser(r.db.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE lower(email) = lower($1)`, email))
}

func (r *repository) userByID(ctx context.Context, id uuid.UUID) (user, error) {
	return scanUser(r.db.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE id = $1`, id))
}

func (r *repository) recordFailedLogin(ctx context.Context, id uuid.UUID, maxAttempts int, lockout time.Duration) (*time.Time, error) {
	var lockedUntil *time.Time
	err := r.db.QueryRow(ctx, `
		UPDATE users SET
			failed_login_count = CASE WHEN failed_login_count + 1 >= $2 THEN 0 ELSE failed_login_count + 1 END,
			locked_until       = CASE WHEN failed_login_count + 1 >= $2 THEN now() + make_interval(secs => $3) ELSE NULL END
		WHERE id = $1
		RETURNING locked_until`,
		id, maxAttempts, lockout.Seconds()).Scan(&lockedUntil)
	if err != nil {
		return nil, fmt.Errorf("record failed login: %w", err)
	}
	return lockedUntil, nil
}

func (r *repository) clearFailedLogins(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.Exec(ctx, `
		UPDATE users SET failed_login_count = 0, locked_until = NULL
		WHERE id = $1 AND (failed_login_count <> 0 OR locked_until IS NOT NULL)`, id)
	if err != nil {
		return fmt.Errorf("clear failed logins: %w", err)
	}
	return nil
}

func (r *repository) updatePasswordHash(ctx context.Context, id uuid.UUID, hash string) error {
	_, err := r.db.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id = $1`, id, hash)
	if err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	return nil
}

func (r *repository) insertRefreshToken(ctx context.Context, userID, familyID uuid.UUID, hash []byte, expiresAt time.Time) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at) VALUES ($1, $2, $3, $4)`,
		userID, familyID, hash, expiresAt)
	if err != nil {
		return fmt.Errorf("insert refresh token: %w", err)
	}
	return nil
}

// refreshTokenForUpdate locks the row so concurrent refreshes of the same
// token are serialised: the second one sees it already revoked.
func (r *repository) refreshTokenForUpdate(ctx context.Context, hash []byte) (refreshToken, error) {
	var t refreshToken
	err := r.db.QueryRow(ctx, `
		SELECT id, user_id, family_id, expires_at, revoked_at
		FROM refresh_tokens WHERE token_hash = $1 FOR UPDATE`, hash).
		Scan(&t.ID, &t.UserID, &t.FamilyID, &t.ExpiresAt, &t.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return refreshToken{}, ErrInvalidRefreshToken
	}
	if err != nil {
		return refreshToken{}, fmt.Errorf("select refresh token: %w", err)
	}
	return t, nil
}

func (r *repository) revokeRefreshToken(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL`, id)
	if err != nil {
		return fmt.Errorf("revoke refresh token: %w", err)
	}
	return nil
}

// revokeFamily revokes every live token in a session and returns how many
// were still live.
func (r *repository) revokeFamily(ctx context.Context, userID, familyID uuid.UUID) (int64, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE refresh_tokens SET revoked_at = now()
		WHERE user_id = $1 AND family_id = $2 AND revoked_at IS NULL`, userID, familyID)
	if err != nil {
		return 0, fmt.Errorf("revoke session: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (r *repository) revokeOtherSessions(ctx context.Context, userID, keepFamilyID uuid.UUID) error {
	_, err := r.db.Exec(ctx, `
		UPDATE refresh_tokens SET revoked_at = now()
		WHERE user_id = $1 AND family_id <> $2 AND revoked_at IS NULL`, userID, keepFamilyID)
	if err != nil {
		return fmt.Errorf("revoke other sessions: %w", err)
	}
	return nil
}

func (r *repository) insertSecurityEvent(ctx context.Context, userID uuid.UUID, t eventType, meta RequestMeta, metadata map[string]any) error {
	if metadata == nil {
		metadata = map[string]any{}
	}
	var ip any
	if addr, err := netip.ParseAddr(meta.IP); err == nil {
		ip = addr.String()
	}
	var ua any
	if s := truncateRunes(strings.ToValidUTF8(meta.UserAgent, ""), 512); s != "" {
		ua = s
	}
	_, err := r.db.Exec(ctx, `
		INSERT INTO security_events (user_id, event_type, ip_address, user_agent, metadata)
		VALUES ($1, $2, $3, $4, $5)`, userID, string(t), ip, ua, metadata)
	if err != nil {
		return fmt.Errorf("insert security event: %w", err)
	}
	return nil
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
