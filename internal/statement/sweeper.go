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
//   - deletes expired statements' PDFs from S3
//
// Every step is a conditional UPDATE or an idempotent job, so several API
// tasks can run sweepers at the same time.
type Sweeper struct {
	repo        *repository
	store       Store
	queue       Enqueuer
	maxAttempts int
	staleAfter  time.Duration
	log         *slog.Logger
}

func NewSweeper(pool *pgxpool.Pool, store Store, queue Enqueuer, maxAttempts int, log *slog.Logger) *Sweeper {
	return &Sweeper{
		repo:        newRepository(pool),
		store:       store,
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

	// Wait out the longest download-link lifetime after expiry before deleting.
	expired, err := s.repo.expiredObjects(ctx, maxLinkTTL, 100)
	if err != nil {
		s.log.ErrorContext(ctx, "sweep: expired objects", "error", err)
		return
	}
	for _, o := range expired {
		if err := s.store.Delete(ctx, o.Key); err != nil {
			s.log.ErrorContext(ctx, "sweep: delete object", "statement_id", o.ID, "error", err)
			continue
		}
		if err := s.repo.clearS3Key(ctx, o.ID); err != nil {
			s.log.ErrorContext(ctx, "sweep: clear key", "statement_id", o.ID, "error", err)
		}
	}
}
