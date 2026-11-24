package auth

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wiredmartian/secure-statement-delivery/internal/audit"
	"github.com/wiredmartian/secure-statement-delivery/internal/database"
)

const (
	maxFailedLogins = 5
	lockoutDuration = 15 * time.Minute
)

type Service struct {
	pool       *pgxpool.Pool
	repo       *repository
	events     *audit.Repository
	tokens     *TokenIssuer
	refreshTTL time.Duration
	log        *slog.Logger
	now        func() time.Time
}

func NewService(pool *pgxpool.Pool, tokens *TokenIssuer, refreshTTL time.Duration, log *slog.Logger) *Service {
	return &Service{
		pool:       pool,
		repo:       newRepository(pool),
		events:     audit.NewRepository(pool),
		tokens:     tokens,
		refreshTTL: refreshTTL,
		log:        log,
		now:        time.Now,
	}
}

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// Register creates an account and returns its ID.
func (s *Service) Register(ctx context.Context, email, password, fullName string) (uuid.UUID, error) {
	email = normalizeEmail(email)
	if err := validatePassword(password, email); err != nil {
		return uuid.Nil, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return uuid.Nil, err
	}
	return s.repo.createUser(ctx, email, hash, fullName)
}

// Login verifies credentials and starts a new session. Unknown email and wrong
// password both return ErrInvalidCredentials and take the same time.
func (s *Service) Login(ctx context.Context, email, password string, meta RequestMeta) (TokenPair, error) {
	u, err := s.repo.userByEmail(ctx, normalizeEmail(email))
	if errors.Is(err, errUserNotFound) {
		equalizeTiming(password)
		return TokenPair{}, ErrInvalidCredentials
	}
	if err != nil {
		return TokenPair{}, err
	}

	if u.LockedUntil != nil && u.LockedUntil.After(s.now()) {
		return TokenPair{}, &LockedError{Until: *u.LockedUntil}
	}

	ok, err := verifyPassword(password, u.PasswordHash)
	if err != nil {
		return TokenPair{}, err
	}
	if !ok {
		lockedUntil, err := s.repo.recordFailedLogin(ctx, u.ID, maxFailedLogins, lockoutDuration)
		if err != nil {
			return TokenPair{}, err
		}
		s.recordEvent(ctx, u.ID, audit.EventLoginFailed, meta, nil)
		if lockedUntil != nil {
			s.recordEvent(ctx, u.ID, audit.EventAccountLocked, meta, map[string]any{"locked_until": lockedUntil})
			return TokenPair{}, &LockedError{Until: *lockedUntil}
		}
		return TokenPair{}, ErrInvalidCredentials
	}

	if err := s.repo.clearFailedLogins(ctx, u.ID); err != nil {
		return TokenPair{}, err
	}
	sessionID := uuid.New()
	pair, err := s.issueTokens(ctx, s.repo, u.ID, sessionID)
	if err != nil {
		return TokenPair{}, err
	}
	s.recordEvent(ctx, u.ID, audit.EventLoginSucceeded, meta, map[string]any{"session_id": sessionID})
	return pair, nil
}

// Refresh rotates a refresh token. Presenting a token that was already rotated
// means it was copied, so the whole session is revoked.
func (s *Service) Refresh(ctx context.Context, rawToken string, meta RequestMeta) (TokenPair, error) {
	var (
		pair    TokenPair
		reused  bool
		session refreshToken
	)
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := newRepository(tx)
		tok, err := repo.refreshTokenForUpdate(ctx, hashRefreshToken(rawToken))
		if err != nil {
			return err
		}
		session = tok

		if tok.RevokedAt != nil {
			// Only a real reuse if the session still had a live token; otherwise
			// the session was already ended (logout, password change, earlier reuse).
			live, err := repo.revokeFamily(ctx, tok.UserID, tok.FamilyID)
			if err != nil {
				return err
			}
			reused = live > 0
			return nil // commit the revocation, then report the error below
		}
		if !tok.ExpiresAt.After(s.now()) {
			return ErrInvalidRefreshToken
		}
		if err := repo.revokeRefreshToken(ctx, tok.ID); err != nil {
			return err
		}
		pair, err = s.issueTokens(ctx, repo, tok.UserID, tok.FamilyID)
		return err
	})
	if err != nil {
		return TokenPair{}, err
	}
	if session.RevokedAt != nil {
		if reused {
			s.log.WarnContext(ctx, "refresh token reuse detected; session revoked",
				"user_id", session.UserID, "session_id", session.FamilyID)
			s.recordEvent(ctx, session.UserID, audit.EventRefreshTokenReuse, meta, map[string]any{"session_id": session.FamilyID})
		}
		return TokenPair{}, ErrInvalidRefreshToken
	}
	return pair, nil
}

// Logout ends the caller's current session. It is idempotent.
func (s *Service) Logout(ctx context.Context, p Principal, meta RequestMeta) error {
	if _, err := s.repo.revokeFamily(ctx, p.UserID, p.SessionID); err != nil {
		return err
	}
	s.recordEvent(ctx, p.UserID, audit.EventLogout, meta, map[string]any{"session_id": p.SessionID})
	return nil
}

// ChangePassword verifies the current password, stores the new one and
// revokes every other session. The caller's own session stays signed in.
func (s *Service) ChangePassword(ctx context.Context, p Principal, current, next string, meta RequestMeta) error {
	u, err := s.repo.userByID(ctx, p.UserID)
	if errors.Is(err, errUserNotFound) {
		return ErrInvalidCredentials
	}
	if err != nil {
		return err
	}
	ok, err := verifyPassword(current, u.PasswordHash)
	if err != nil {
		return err
	}
	if !ok {
		return ErrInvalidCurrentPassword
	}
	if current == next {
		return &PasswordPolicyError{Reason: "new password must be different from the current password"}
	}
	if err := validatePassword(next, u.Email); err != nil {
		return err
	}
	hash, err := HashPassword(next)
	if err != nil {
		return err
	}

	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := newRepository(tx)
		if err := repo.updatePasswordHash(ctx, u.ID, hash); err != nil {
			return err
		}
		return repo.revokeOtherSessions(ctx, u.ID, p.SessionID)
	})
	if err != nil {
		return err
	}
	s.recordEvent(ctx, u.ID, audit.EventPasswordChanged, meta, nil)
	return nil
}

func (s *Service) issueTokens(ctx context.Context, repo *repository, userID, sessionID uuid.UUID) (TokenPair, error) {
	raw, hash, err := newRefreshToken()
	if err != nil {
		return TokenPair{}, err
	}
	refreshExp := s.now().Add(s.refreshTTL)
	if err := repo.insertRefreshToken(ctx, userID, sessionID, hash, refreshExp); err != nil {
		return TokenPair{}, err
	}
	access, accessExp, err := s.tokens.Issue(userID, sessionID)
	if err != nil {
		return TokenPair{}, err
	}
	return TokenPair{
		AccessToken:           access,
		AccessTokenExpiresAt:  accessExp,
		RefreshToken:          raw,
		RefreshTokenExpiresAt: refreshExp,
	}, nil
}

// recordEvent writes to the security log. A failure is logged but never fails
// the request that triggered it.
func (s *Service) recordEvent(ctx context.Context, userID uuid.UUID, t audit.EventType, meta RequestMeta, metadata map[string]any) {
	err := s.events.RecordEvent(context.WithoutCancel(ctx), audit.Event{
		UserID: userID, Type: t, IP: meta.IP, UserAgent: meta.UserAgent, Metadata: metadata,
	})
	if err != nil {
		s.log.ErrorContext(ctx, "record security event failed", "event_type", string(t), "error", err)
	}
}
