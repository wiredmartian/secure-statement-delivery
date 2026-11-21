package statement

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wiredmartian/secure-statement-delivery/internal/account"
	"github.com/wiredmartian/secure-statement-delivery/internal/audit"
	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
)

// Store is the object storage the service needs; *storage.S3 implements it.
type Store interface {
	Put(ctx context.Context, key string, body io.Reader, size int64) error
	Delete(ctx context.Context, key string) error
	PresignGet(ctx context.Context, key, filename string, ttl time.Duration) (string, error)
}

// Enqueuer hands a statement ID to the generation workers.
type Enqueuer interface {
	Enqueue(id uuid.UUID) bool
}

type Config struct {
	// Retention is how long a generated PDF stays downloadable. Keep it in line
	// with the S3 lifecycle rule that deletes the objects.
	Retention time.Duration
	// RequestsPerHour caps new statements per customer. Reused statements don't count.
	RequestsPerHour int
}

// RequestMeta is client information recorded in the audit log.
type RequestMeta struct {
	IP        string
	UserAgent string
}

type Service struct {
	repo     *repository
	accounts *account.Repository
	audit    *audit.Repository
	store    Store
	queue    Enqueuer
	cfg      Config
	log      *slog.Logger
	now      func() time.Time
}

func NewService(pool *pgxpool.Pool, store Store, queue Enqueuer, cfg Config, log *slog.Logger) *Service {
	return &Service{
		repo:     newRepository(pool),
		accounts: account.NewRepository(pool),
		audit:    audit.NewRepository(pool),
		store:    store,
		queue:    queue,
		cfg:      cfg,
		log:      log,
		now:      time.Now,
	}
}

type RequestInput struct {
	AccountID      uuid.UUID
	StartDate      time.Time
	EndDate        time.Time
	IdempotencyKey string
}

// Request returns the statement for the requested account and range: an
// existing live one when it can be reused, or a new pending one that has been
// queued for generation.
func (s *Service) Request(ctx context.Context, userID uuid.UUID, in RequestInput) (Statement, error) {
	if _, err := s.accounts.Get(ctx, userID, in.AccountID); err != nil {
		if errors.Is(err, account.ErrNotFound) {
			return Statement{}, ErrAccountNotFound
		}
		return Statement{}, err
	}
	start, end := in.StartDate, in.EndDate
	if err := validateRange(start, end, dateOnly(s.now())); err != nil {
		return Statement{}, err
	}

	var key *string
	if in.IdempotencyKey != "" {
		key = &in.IdempotencyKey
		existing, err := s.repo.byIdempotencyKey(ctx, userID, in.IdempotencyKey)
		if err == nil {
			return replay(existing, in.AccountID, start, end)
		}
		if !errors.Is(err, ErrNotFound) {
			return Statement{}, err
		}
	}

	if existing, ok, err := s.reusable(ctx, in.AccountID, start, end); err != nil || ok {
		return existing, err
	}

	if err := s.checkRateLimit(ctx, userID); err != nil {
		return Statement{}, err
	}

	st, inserted, err := s.repo.insert(ctx, newStatement{
		AccountID: in.AccountID, UserID: userID, Start: start, End: end, IdempotencyKey: key,
	})
	if err != nil {
		return Statement{}, err
	}
	if !inserted {
		// A concurrent request won the race; return what it created.
		if key != nil {
			if existing, err := s.repo.byIdempotencyKey(ctx, userID, *key); err == nil {
				return replay(existing, in.AccountID, start, end)
			}
		}
		if existing, err := s.repo.liveForRange(ctx, in.AccountID, start, end); err == nil {
			return existing, nil
		}
		return Statement{}, errors.New("statement insert conflicted but no matching row was found")
	}

	if !s.queue.Enqueue(st.ID) {
		s.log.WarnContext(ctx, "generation queue full; the sweeper will pick the statement up", "statement_id", st.ID)
	}
	return st, nil
}

// replay answers a retried request that carried the same Idempotency-Key.
func replay(existing Statement, accountID uuid.UUID, start, end time.Time) (Statement, error) {
	if existing.DeletedAt != nil || existing.AccountID != accountID ||
		!existing.StartDate.Equal(start) || !existing.EndDate.Equal(end) {
		return Statement{}, ErrIdempotencyKeyReused
	}
	return existing, nil
}

// reusable returns the live statement for the range if it can be served as
// is. A ready statement whose PDF expired or no longer matches the ledger is
// retired so a fresh one can be generated.
func (s *Service) reusable(ctx context.Context, accountID uuid.UUID, start, end time.Time) (Statement, bool, error) {
	live, err := s.repo.liveForRange(ctx, accountID, start, end)
	if errors.Is(err, ErrNotFound) {
		return Statement{}, false, nil
	}
	if err != nil {
		return Statement{}, false, err
	}
	if live.InFlight() {
		return live, true, nil
	}
	if live.Status == StatusReady && live.SourceMaxTransactionID != nil {
		stale, err := s.repo.hasNewerTransactions(ctx, accountID, end, *live.SourceMaxTransactionID)
		if err != nil {
			return Statement{}, false, err
		}
		if !stale {
			return live, true, nil
		}
	}
	if err := s.repo.markExpired(ctx, live.ID); err != nil {
		return Statement{}, false, err
	}
	return Statement{}, false, nil
}

func (s *Service) checkRateLimit(ctx context.Context, userID uuid.UUID) error {
	if s.cfg.RequestsPerHour <= 0 {
		return nil
	}
	now := s.now()
	n, oldest, err := s.repo.recentRequests(ctx, userID, now.Add(-time.Hour))
	if err != nil {
		return err
	}
	if n < s.cfg.RequestsPerHour {
		return nil
	}
	retry := time.Minute
	if oldest != nil {
		retry = max(time.Second, oldest.Add(time.Hour).Sub(now))
	}
	return &RateLimitError{RetryAfter: retry}
}

// Get returns one of the caller's statements.
func (s *Service) Get(ctx context.Context, userID, id uuid.UUID) (Statement, error) {
	return s.repo.get(ctx, userID, id, false)
}

type ListInput struct {
	AccountID *uuid.UUID
	Status    string
	Cursor    *httpx.Cursor
	PageSize  int
}

// List returns a page of the caller's statements, newest first, and the
// cursor for the next page ("" when there is none).
func (s *Service) List(ctx context.Context, userID uuid.UUID, in ListInput) ([]Statement, string, error) {
	if in.AccountID != nil {
		if _, err := s.accounts.Get(ctx, userID, *in.AccountID); err != nil {
			if errors.Is(err, account.ErrNotFound) {
				return nil, "", ErrAccountNotFound
			}
			return nil, "", err
		}
	}
	items, more, err := s.repo.list(ctx, listFilter{
		UserID: userID, AccountID: in.AccountID, Status: in.Status, Cursor: in.Cursor, Limit: in.PageSize,
	})
	if err != nil {
		return nil, "", err
	}
	next := ""
	if more {
		last := items[len(items)-1]
		next = httpx.EncodeCursor(httpx.Cursor{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return items, next, nil
}

// DownloadLink is a presigned URL and when it stops working.
type DownloadLink struct {
	URL       string
	ExpiresAt time.Time
}

// IssueDownloadLink records the issue in the audit log and returns a
// short-lived presigned URL. No link is returned unless the audit row was written.
func (s *Service) IssueDownloadLink(ctx context.Context, userID, id uuid.UUID, ttl time.Duration, meta RequestMeta) (DownloadLink, error) {
	st, err := s.repo.get(ctx, userID, id, true)
	if err != nil {
		return DownloadLink{}, err
	}
	switch {
	case st.DeletedAt != nil:
		return DownloadLink{}, &GoneError{Reason: "statement has been deleted"}
	case st.Status == StatusExpired:
		return DownloadLink{}, &GoneError{Reason: "statement has expired; request it again"}
	case st.Status != StatusReady || st.S3Key == nil:
		return DownloadLink{}, ErrNotReady
	}

	expiresAt := s.now().Add(ttl).UTC().Truncate(time.Second)
	if err := s.audit.RecordDownload(ctx, audit.DownloadRecord{
		StatementID: st.ID, AccountID: st.AccountID, UserID: userID,
		LinkExpiresAt: expiresAt, IP: meta.IP, UserAgent: meta.UserAgent,
	}); err != nil {
		return DownloadLink{}, err
	}

	filename := fmt.Sprintf("statement_%s_to_%s.pdf", st.StartDate.Format(time.DateOnly), st.EndDate.Format(time.DateOnly))
	url, err := s.store.PresignGet(ctx, *st.S3Key, filename, ttl)
	if err != nil {
		return DownloadLink{}, err
	}

	s.recordEvent(ctx, userID, audit.EventDownloadLinkIssued, meta, map[string]any{
		"statement_id": st.ID, "link_expires_at": expiresAt,
	})
	return DownloadLink{URL: url, ExpiresAt: expiresAt}, nil
}

// Delete soft-deletes the statement and removes its PDF. If S3 is briefly
// unavailable the sweeper retries the object delete; the statement is already
// unreachable either way.
func (s *Service) Delete(ctx context.Context, userID, id uuid.UUID, meta RequestMeta) error {
	st, err := s.repo.softDelete(ctx, userID, id)
	if err != nil {
		return err
	}
	if st.S3Key != nil {
		if err := s.store.Delete(ctx, *st.S3Key); err != nil {
			s.log.ErrorContext(ctx, "delete statement object failed; will retry", "statement_id", id, "error", err)
		} else if err := s.repo.clearS3Key(ctx, id); err != nil {
			s.log.ErrorContext(ctx, "clear statement key failed", "statement_id", id, "error", err)
		}
	}
	s.recordEvent(ctx, userID, audit.EventStatementDeleted, meta, map[string]any{"statement_id": id})
	return nil
}

// Downloads returns the link-issue history of one of the caller's statements,
// including deleted ones.
func (s *Service) Downloads(ctx context.Context, userID, id uuid.UUID) ([]audit.Download, error) {
	if _, err := s.repo.get(ctx, userID, id, true); err != nil {
		return nil, err
	}
	return s.audit.Downloads(ctx, id, userID, 100)
}

func (s *Service) recordEvent(ctx context.Context, userID uuid.UUID, t audit.EventType, meta RequestMeta, metadata map[string]any) {
	err := s.audit.RecordEvent(context.WithoutCancel(ctx), audit.Event{
		UserID: userID, Type: t, IP: meta.IP, UserAgent: meta.UserAgent, Metadata: metadata,
	})
	if err != nil {
		s.log.ErrorContext(ctx, "record security event failed", "event_type", string(t), "error", err)
	}
}
