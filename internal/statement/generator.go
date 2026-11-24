package statement

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wiredmartian/secure-statement-delivery/internal/pdf"
)

const (
	batchSize = 1000
	// Shown to the customer; the real error is only logged.
	failedMessage = "We could not generate this statement. Please request it again."
)

type GeneratorConfig struct {
	BankName string
	// Retention is how long a generated PDF stays downloadable. The S3
	// lifecycle rule must keep objects for longer (retention + 1 day).
	Retention   time.Duration
	MaxAttempts int
}

// Generator turns a pending statement into a PDF in S3. It is the worker
// pool's job handler and is safe to call more than once for the same ID.
type Generator struct {
	pool  *pgxpool.Pool
	repo  *repository
	store Store
	cfg   GeneratorConfig
	log   *slog.Logger
	now   func() time.Time
}

func NewGenerator(pool *pgxpool.Pool, store Store, cfg GeneratorConfig, log *slog.Logger) *Generator {
	return &Generator{pool: pool, repo: newRepository(pool), store: store, cfg: cfg, log: log, now: time.Now}
}

// Generate claims the statement and builds it. A statement that is no longer
// pending (already done or claimed by another worker) is skipped.
func (g *Generator) Generate(ctx context.Context, id uuid.UUID) error {
	j, err := g.repo.claim(ctx, id)
	if errors.Is(err, errNotClaimable) {
		return nil
	}
	if err != nil {
		return err
	}

	started := g.now()
	size, txCount, err := g.build(ctx, j)
	if err != nil {
		g.handleFailure(ctx, j, err)
		return fmt.Errorf("generate statement %s (attempt %d): %w", id, j.Attempts, err)
	}
	g.log.InfoContext(ctx, "statement generated", "statement_id", id, "transactions", txCount,
		"bytes", size, "duration_ms", g.now().Sub(started).Milliseconds())
	return nil
}

func (g *Generator) build(ctx context.Context, j job) (size int64, txCount int, err error) {
	f, err := os.CreateTemp("", "statement-*.pdf")
	if err != nil {
		return 0, 0, fmt.Errorf("create temp file: %w", err)
	}
	defer os.Remove(f.Name())
	defer f.Close()

	watermark, txCount, err := g.render(ctx, j, f)
	if err != nil {
		return 0, 0, err
	}
	size, err = f.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, 0, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, 0, err
	}

	key := objectKey(j)
	if err := g.store.Put(ctx, key, f, size); err != nil {
		return 0, 0, err
	}
	ok, err := g.repo.markReady(ctx, j.ID, key, size, watermark, g.cfg.Retention)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		// The sweeper reclaimed this job as stuck and another attempt owns it
		// now. That attempt writes the same key, so the object is left alone.
		g.log.WarnContext(ctx, "statement reclaimed during generation; result not recorded", "statement_id", j.ID)
	}
	return size, txCount, nil
}

// objectKey groups objects by owner and account; the statement ID makes it unique.
func objectKey(j job) string {
	return fmt.Sprintf("statements/%s/%s/%s.pdf", j.UserID, j.AccountID, j.ID)
}

type summary struct {
	opening, credits, debits, closing string
	count                             int
	watermark                         int64
}

// render reads the period inside one repeatable-read snapshot, so the summary,
// page count and rows always agree, and streams rows into the PDF in batches.
// It returns the watermark (highest transaction ID visible in the snapshot).
func (g *Generator) render(ctx context.Context, j job, out io.Writer) (int64, int, error) {
	tx, err := g.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, 0, fmt.Errorf("begin snapshot: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only

	from := j.Start
	until := j.End.AddDate(0, 0, 1) // exclusive

	var sum summary
	err = tx.QueryRow(ctx, `
		WITH opening AS (
			SELECT COALESCE((
				SELECT balance_after FROM transactions
				WHERE account_id = $1 AND posted_at < $2
				ORDER BY posted_at DESC, id DESC LIMIT 1), 0) AS balance
		), period AS (
			SELECT COALESCE(sum(amount) FILTER (WHERE amount > 0), 0) AS credits,
			       COALESCE(sum(amount) FILTER (WHERE amount < 0), 0) AS debits,
			       count(*) AS n
			FROM transactions WHERE account_id = $1 AND posted_at >= $2 AND posted_at < $3
		)
		SELECT o.balance::text, p.credits::text, p.debits::text, (o.balance + p.credits + p.debits)::text, p.n,
		       (SELECT COALESCE(max(id), 0) FROM transactions WHERE account_id = $1 AND posted_at < $3)
		FROM opening o, period p`, j.AccountID, from, until).
		Scan(&sum.opening, &sum.credits, &sum.debits, &sum.closing, &sum.count, &sum.watermark)
	if err != nil {
		return 0, 0, fmt.Errorf("summarise period: %w", err)
	}

	w, err := pdf.NewStatement(out, pdf.StatementHeader{
		BankName:         g.cfg.BankName,
		HolderName:       j.HolderName,
		AccountNumber:    j.AccountNumber,
		AccountType:      j.AccountType,
		Currency:         j.Currency,
		From:             j.Start,
		To:               j.End,
		GeneratedAt:      g.now(),
		OpeningBalance:   sum.opening,
		TotalCredits:     sum.credits,
		TotalDebits:      sum.debits,
		ClosingBalance:   sum.closing,
		TransactionCount: sum.count,
	})
	if err != nil {
		return 0, 0, err
	}

	// Keyset pagination: at most batchSize rows are held in memory at a time.
	cursorAt, cursorID := from, int64(0)
	batch := make([]pdf.StatementLine, 0, batchSize)
	for {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		rows, err := tx.Query(ctx, `
			SELECT id, posted_at, description, amount::text, balance_after::text
			FROM transactions
			WHERE account_id = $1 AND posted_at >= $2 AND posted_at < $3 AND (posted_at, id) > ($4, $5)
			ORDER BY posted_at, id
			LIMIT $6`, j.AccountID, from, until, cursorAt, cursorID, batchSize)
		if err != nil {
			return 0, 0, fmt.Errorf("read transactions: %w", err)
		}
		batch = batch[:0]
		for rows.Next() {
			var l pdf.StatementLine
			if err := rows.Scan(&cursorID, &cursorAt, &l.Description, &l.Amount, &l.Balance); err != nil {
				rows.Close()
				return 0, 0, fmt.Errorf("scan transaction: %w", err)
			}
			l.Date = cursorAt.UTC()
			batch = append(batch, l)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, 0, fmt.Errorf("read transactions: %w", err)
		}
		for _, l := range batch {
			if err := w.Add(l); err != nil {
				return 0, 0, err
			}
		}
		if len(batch) < batchSize {
			break
		}
	}
	if err := w.Close(); err != nil {
		return 0, 0, err
	}
	return sum.watermark, sum.count, nil
}

// handleFailure retries with backoff (via the sweeper) until attempts run
// out, then marks the statement failed. On shutdown the statement goes back
// to pending so another task can finish it.
func (g *Generator) handleFailure(ctx context.Context, j job, cause error) {
	bg := context.WithoutCancel(ctx)
	var err error
	switch {
	case ctx.Err() != nil, j.Attempts < g.cfg.MaxAttempts:
		err = g.repo.markRetry(bg, j.ID)
	default:
		err = g.repo.markFailed(bg, j.ID, failedMessage)
	}
	if err != nil {
		g.log.ErrorContext(bg, "record generation failure failed", "statement_id", j.ID, "cause", cause, "error", err)
	}
}
