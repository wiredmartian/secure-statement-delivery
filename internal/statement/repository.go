package statement

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wiredmartian/secure-statement-delivery/internal/database"
	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
)

type repository struct{ db database.DBTX }

func newRepository(db database.DBTX) *repository { return &repository{db: db} }

// effectiveStatus reports a ready statement past its expiry as expired, so
// reads are correct even before the sweeper updates the row.
const effectiveStatus = `CASE WHEN s.status = 'ready' AND s.expires_at <= now() THEN 'expired' ELSE s.status END`

const columns = `s.id, s.account_id, s.user_id, s.start_date, s.end_date, ` + effectiveStatus + `,
	s.s3_key, s.file_size, s.idempotency_key, s.error_message, s.source_max_transaction_id,
	s.created_at, s.completed_at, s.expires_at, s.deleted_at`

func scan(row pgx.Row) (Statement, error) {
	var s Statement
	err := row.Scan(&s.ID, &s.AccountID, &s.UserID, &s.StartDate, &s.EndDate, &s.Status,
		&s.S3Key, &s.FileSize, &s.IdempotencyKey, &s.ErrorMessage, &s.SourceMaxTransactionID,
		&s.CreatedAt, &s.CompletedAt, &s.ExpiresAt, &s.DeletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Statement{}, ErrNotFound
	}
	if err != nil {
		return Statement{}, fmt.Errorf("scan statement: %w", err)
	}
	return s, nil
}

// get returns a statement owned by userID. Soft-deleted rows are only
// returned when includeDeleted is set.
func (r *repository) get(ctx context.Context, userID, id uuid.UUID, includeDeleted bool) (Statement, error) {
	q := `SELECT ` + columns + ` FROM statements s WHERE s.id = $1 AND s.user_id = $2`
	if !includeDeleted {
		q += ` AND s.deleted_at IS NULL`
	}
	return scan(r.db.QueryRow(ctx, q, id, userID))
}

func (r *repository) byIdempotencyKey(ctx context.Context, userID uuid.UUID, key string) (Statement, error) {
	return scan(r.db.QueryRow(ctx,
		`SELECT `+columns+` FROM statements s WHERE s.user_id = $1 AND s.idempotency_key = $2`, userID, key))
}

// liveForRange returns the statement occupying the unique live slot for an
// account and date range, if any.
func (r *repository) liveForRange(ctx context.Context, accountID uuid.UUID, start, end time.Time) (Statement, error) {
	return scan(r.db.QueryRow(ctx, `
		SELECT `+columns+` FROM statements s
		WHERE s.account_id = $1 AND s.start_date = $2 AND s.end_date = $3
		  AND s.deleted_at IS NULL AND s.status IN ('pending', 'processing', 'ready')`,
		accountID, start, end))
}

// hasNewerTransactions reports whether any transaction up to the end of the
// range arrived after the PDF was built. Transactions before the range count
// too, because they change the opening balance.
func (r *repository) hasNewerTransactions(ctx context.Context, accountID uuid.UUID, end time.Time, watermark int64) (bool, error) {
	var newer bool
	err := r.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM transactions WHERE account_id = $1 AND posted_at < $2 AND id > $3)`,
		accountID, end.AddDate(0, 0, 1), watermark).Scan(&newer)
	if err != nil {
		return false, fmt.Errorf("check newer transactions: %w", err)
	}
	return newer, nil
}

// markExpired releases a ready statement's live slot so the range can be regenerated.
func (r *repository) markExpired(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.Exec(ctx, `UPDATE statements SET status = 'expired' WHERE id = $1 AND status = 'ready'`, id)
	if err != nil {
		return fmt.Errorf("expire statement: %w", err)
	}
	return nil
}

// recentRequests counts statements the user created since `since`.
func (r *repository) recentRequests(ctx context.Context, userID uuid.UUID, since time.Time) (int, *time.Time, error) {
	var n int
	var oldest *time.Time
	err := r.db.QueryRow(ctx, `SELECT count(*), min(created_at) FROM statements WHERE user_id = $1 AND created_at >= $2`,
		userID, since).Scan(&n, &oldest)
	if err != nil {
		return 0, nil, fmt.Errorf("count recent requests: %w", err)
	}
	return n, oldest, nil
}

type newStatement struct {
	AccountID      uuid.UUID
	UserID         uuid.UUID
	Start, End     time.Time
	IdempotencyKey *string
}

// insert creates a pending statement. It returns inserted=false if a unique
// index (live range or idempotency key) already holds an equivalent row.
func (r *repository) insert(ctx context.Context, n newStatement) (Statement, bool, error) {
	s, err := scan(r.db.QueryRow(ctx, `
		INSERT INTO statements AS s (account_id, user_id, start_date, end_date, idempotency_key)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT DO NOTHING
		RETURNING `+columns,
		n.AccountID, n.UserID, n.Start, n.End, n.IdempotencyKey))
	if errors.Is(err, ErrNotFound) {
		return Statement{}, false, nil
	}
	if err != nil {
		return Statement{}, false, fmt.Errorf("insert statement: %w", err)
	}
	return s, true, nil
}

type listFilter struct {
	UserID    uuid.UUID
	AccountID *uuid.UUID
	Status    string
	Cursor    *httpx.Cursor
	Limit     int
}

// list returns up to f.Limit statements, newest first, and whether more exist.
func (r *repository) list(ctx context.Context, f listFilter) ([]Statement, bool, error) {
	where := []string{"s.user_id = $1", "s.deleted_at IS NULL"}
	args := []any{f.UserID}
	add := func(cond string, vals ...any) {
		placeholders := make([]any, len(vals))
		for i, v := range vals {
			args = append(args, v)
			placeholders[i] = len(args)
		}
		where = append(where, fmt.Sprintf(cond, placeholders...))
	}
	if f.AccountID != nil {
		add("s.account_id = $%d", *f.AccountID)
	}
	if f.Status != "" {
		add("("+effectiveStatus+") = $%d", f.Status)
	}
	if f.Cursor != nil {
		add("(s.created_at, s.id) < ($%d, $%d)", f.Cursor.CreatedAt, f.Cursor.ID)
	}
	args = append(args, f.Limit+1)
	q := fmt.Sprintf(`SELECT %s FROM statements s WHERE %s ORDER BY s.created_at DESC, s.id DESC LIMIT $%d`,
		columns, strings.Join(where, " AND "), len(args))

	rows, err := r.db.Query(ctx, q, args...)
	if err != nil {
		return nil, false, fmt.Errorf("list statements: %w", err)
	}
	defer rows.Close()
	out := make([]Statement, 0, f.Limit)
	for rows.Next() {
		s, err := scan(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("list statements: %w", err)
	}
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	return out, more, nil
}

// softDelete marks a statement deleted and returns it (including its S3 key).
func (r *repository) softDelete(ctx context.Context, userID, id uuid.UUID) (Statement, error) {
	return scan(r.db.QueryRow(ctx, `
		UPDATE statements s SET deleted_at = now()
		WHERE s.id = $1 AND s.user_id = $2 AND s.deleted_at IS NULL
		RETURNING `+columns, id, userID))
}

// clearS3Key records that a deleted statement's object is gone.
func (r *repository) clearS3Key(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.Exec(ctx, `UPDATE statements SET s3_key = NULL WHERE id = $1 AND deleted_at IS NOT NULL`, id)
	if err != nil {
		return fmt.Errorf("clear s3 key: %w", err)
	}
	return nil
}

// --- worker queries ---

// job is a claimed statement plus what the PDF header needs.
type job struct {
	ID            uuid.UUID
	AccountID     uuid.UUID
	UserID        uuid.UUID
	Start, End    time.Time
	Attempts      int
	AccountNumber string
	AccountType   string
	Currency      string
	HolderName    string
}

var errNotClaimable = errors.New("statement is not pending")

// claim moves a pending statement to processing. Only one worker can win:
// the row lock makes a concurrent claim re-check status and find no row.
func (r *repository) claim(ctx context.Context, id uuid.UUID) (job, error) {
	var j job
	err := r.db.QueryRow(ctx, `
		UPDATE statements s
		SET status = 'processing', started_at = now(), attempts = s.attempts + 1, error_message = NULL
		FROM accounts a JOIN users u ON u.id = a.user_id
		WHERE s.id = $1 AND s.status = 'pending' AND s.deleted_at IS NULL AND a.id = s.account_id
		RETURNING s.id, s.account_id, s.user_id, s.start_date, s.end_date, s.attempts,
		          a.account_number, a.account_type, a.currency, u.full_name`, id).
		Scan(&j.ID, &j.AccountID, &j.UserID, &j.Start, &j.End, &j.Attempts,
			&j.AccountNumber, &j.AccountType, &j.Currency, &j.HolderName)
	if errors.Is(err, pgx.ErrNoRows) {
		return job{}, errNotClaimable
	}
	if err != nil {
		return job{}, fmt.Errorf("claim statement: %w", err)
	}
	return j, nil
}

// markReady completes a statement. It returns false if the statement was
// deleted (or reclaimed) while generating, in which case the caller removes
// the uploaded object.
func (r *repository) markReady(ctx context.Context, id uuid.UUID, key string, size, watermark int64, retention time.Duration) (bool, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE statements
		SET status = 'ready', s3_key = $2, file_size = $3, source_max_transaction_id = $4,
		    completed_at = now(), expires_at = now() + make_interval(secs => $5)
		WHERE id = $1 AND status = 'processing' AND deleted_at IS NULL`,
		id, key, size, watermark, retention.Seconds())
	if err != nil {
		return false, fmt.Errorf("mark ready: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// markRetry returns a statement to pending so the sweeper re-queues it after a backoff.
func (r *repository) markRetry(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.Exec(ctx, `UPDATE statements SET status = 'pending' WHERE id = $1 AND status = 'processing'`, id)
	if err != nil {
		return fmt.Errorf("mark retry: %w", err)
	}
	return nil
}

func (r *repository) markFailed(ctx context.Context, id uuid.UUID, message string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE statements SET status = 'failed', error_message = $2, completed_at = now()
		WHERE id = $1 AND status = 'processing'`, id, message)
	if err != nil {
		return fmt.Errorf("mark failed: %w", err)
	}
	return nil
}

// --- sweeper queries ---

// duePending returns pending statements that should be (re)queued: new ones
// that were never picked up, and retries whose backoff (15s, 30s, 60s, ...) has passed.
func (r *repository) duePending(ctx context.Context, limit int) ([]uuid.UUID, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id FROM statements
		WHERE status = 'pending' AND deleted_at IS NULL
		  AND COALESCE(started_at, created_at) < now() - make_interval(secs => 15 * power(2, attempts))
		ORDER BY created_at
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("select due pending: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// reclaimStale resets statements stuck in processing (e.g. the task died):
// back to pending, or failed once attempts are used up.
func (r *repository) reclaimStale(ctx context.Context, olderThan time.Duration, maxAttempts int, failMessage string) (int64, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE statements SET
			status        = CASE WHEN attempts >= $2 THEN 'failed' ELSE 'pending' END,
			error_message = CASE WHEN attempts >= $2 THEN $3 ELSE NULL END,
			completed_at  = CASE WHEN attempts >= $2 THEN now() ELSE NULL END
		WHERE status = 'processing' AND started_at < now() - make_interval(secs => $1)`,
		olderThan.Seconds(), maxAttempts, failMessage)
	if err != nil {
		return 0, fmt.Errorf("reclaim stale: %w", err)
	}
	return tag.RowsAffected(), nil
}

// expireReady flips ready statements past their retention to expired.
func (r *repository) expireReady(ctx context.Context) (int64, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE statements SET status = 'expired'
		WHERE status = 'ready' AND deleted_at IS NULL AND expires_at <= now()`)
	if err != nil {
		return 0, fmt.Errorf("expire ready: %w", err)
	}
	return tag.RowsAffected(), nil
}

type orphan struct {
	ID  uuid.UUID
	Key string
}

// orphanedObjects lists deleted statements whose S3 object still needs removing.
func (r *repository) orphanedObjects(ctx context.Context, limit int) ([]orphan, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, s3_key FROM statements
		WHERE deleted_at IS NOT NULL AND s3_key IS NOT NULL AND deleted_at < now() - interval '1 minute'
		ORDER BY deleted_at
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("select orphaned objects: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[orphan])
}
