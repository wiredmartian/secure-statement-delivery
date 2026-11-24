package statement

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Sweeper does periodic recovery and cleanup, so nothing depends on an
// in-memory queue surviving:
//   - re-queues pending statements that were never picked up or are due a retry
//   - resets statements stuck in processing after a crash
//   - marks ready statements past retention as expired
//
// It never deletes PDFs: the S3 bucket's lifecycle rule removes them.
//
// Every step is a conditional UPDATE or an idempotent job, so several API
// tasks can run sweepers at the same time.
type Sweeper struct {
	repo        *repository
	queue       Enqueuer
	maxAttempts int
	staleAfter  time.Duration
	log         *slog.Logger
}

func NewSweeper(pool *pgxpool.Pool, queue Enqueuer, maxAttempts int, log *slog.Logger) *Sweeper {
	return &Sweeper{
		repo:        newRepository(pool),
		queue:       queue,
		maxAttempts: maxAttempts,
		staleAfter:  10 * time.Minute,
		log:         log,
	}
}

// Run sweeps immediately (to recover after a restart) and then every interval
// until ctx is cancelled.
func (s *Sweeper) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		s.sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Sweeper) sweep(ctx context.Context) {
	if n, err := s.repo.reclaimStale(ctx, s.staleAfter, s.maxAttempts, failedMessage); err != nil {
		s.log.ErrorContext(ctx, "sweep: reclaim stale", "error", err)
	} else if n > 0 {
		s.log.WarnContext(ctx, "sweep: reclaimed statements stuck in processing", "count", n)
	}

	if ids, err := s.repo.duePending(ctx, 100); err != nil {
		s.log.ErrorContext(ctx, "sweep: due pending", "error", err)
	} else {
		for _, id := range ids {
			if !s.queue.Enqueue(id) {
				break // queue full; the next sweep continues
			}
		}
	}

	if _, err := s.repo.expireReady(ctx); err != nil {
		s.log.ErrorContext(ctx, "sweep: expire ready", "error", err)
	}
}
