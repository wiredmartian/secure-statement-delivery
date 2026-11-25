package statement

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/wiredmartian/secure-statement-delivery/internal/database/dbtest"
)

func TestSweepRecoversAndExpires(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	user := dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)

	// Never picked up (the queue was full, or the task restarted): due again.
	lost := insert(t, repo, user, acc, "2025-01-01", "2025-01-31")
	exec(t, pool, `UPDATE statements SET created_at = now() - interval '1 minute' WHERE id = $1`, lost.ID)
	// Just requested: the API already queued it, so the sweeper leaves it.
	fresh := insert(t, repo, user, acc, "2025-02-01", "2025-02-28")
	// Stuck in processing (the task died): back to pending and re-queued.
	stuck := insert(t, repo, user, acc, "2025-03-01", "2025-03-31")
	exec(t, pool, `UPDATE statements SET status = 'processing', attempts = 1, started_at = now() - interval '11 minutes' WHERE id = $1`, stuck.ID)
	// Stuck on its last attempt: failed, not retried.
	exhausted := insert(t, repo, user, acc, "2025-04-01", "2025-04-30")
	exec(t, pool, `UPDATE statements SET status = 'processing', attempts = 3, started_at = now() - interval '11 minutes' WHERE id = $1`, exhausted.ID)
	// Ready but past retention: expired.
	old := insert(t, repo, user, acc, "2025-05-01", "2025-05-31")
	makeReady(t, repo, old.ID, 0)
	exec(t, pool, `UPDATE statements SET expires_at = now() - interval '1 second' WHERE id = $1`, old.ID)

	queue := &fakeQueue{}
	NewSweeper(pool, queue, 3, discard).sweep(t.Context())

	got := queue.enqueued()
	slices.SortFunc(got, compareUUID)
	want := []uuid.UUID{lost.ID, stuck.ID}
	slices.SortFunc(want, compareUUID)
	if !slices.Equal(got, want) {
		t.Errorf("enqueued %v, want %v", got, want)
	}
	for id, wantStatus := range map[uuid.UUID]string{
		lost.ID:      StatusPending,
		fresh.ID:     StatusPending,
		stuck.ID:     StatusPending,
		exhausted.ID: StatusFailed,
		old.ID:       StatusExpired,
	} {
		if s := rawStatus(t, pool, id); s != wantStatus {
			t.Errorf("statement %s: %s, want %s", id, s, wantStatus)
		}
	}
	var msg string
	if err := pool.QueryRow(t.Context(), `SELECT error_message FROM statements WHERE id = $1`, exhausted.ID).Scan(&msg); err != nil || msg != failedMessage {
		t.Errorf("failed statement message = %q, %v; want the customer-facing message", msg, err)
	}
}

func TestSweepLeavesWorkForLaterWhenQueueIsFull(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	user := dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)
	st := insert(t, repo, user, acc, "2025-01-01", "2025-01-31")
	exec(t, pool, `UPDATE statements SET created_at = now() - interval '1 minute' WHERE id = $1`, st.ID)

	full := &fakeQueue{full: true}
	NewSweeper(pool, full, 3, discard).sweep(t.Context())
	if s := rawStatus(t, pool, st.ID); s != StatusPending {
		t.Fatalf("status %s, want pending", s)
	}

	// The next sweep, with room in the queue, picks it up.
	queue := &fakeQueue{}
	NewSweeper(pool, queue, 3, discard).sweep(t.Context())
	if got := queue.enqueued(); !slices.Equal(got, []uuid.UUID{st.ID}) {
		t.Fatalf("enqueued %v, want %v", got, st.ID)
	}
}
