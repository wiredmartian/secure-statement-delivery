package statement

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wiredmartian/secure-statement-delivery/internal/database/dbtest"
)

func TestInsertAndGetEnforceOwnership(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	owner, other := dbtest.CreateUser(t, pool), dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, owner)

	st := insert(t, repo, owner, acc, "2025-01-01", "2025-03-31")
	if st.Status != StatusPending || !st.StartDate.Equal(date("2025-01-01")) || !st.EndDate.Equal(date("2025-03-31")) {
		t.Fatalf("unexpected statement: %+v", st)
	}
	if _, err := repo.get(t.Context(), owner, st.ID); err != nil {
		t.Fatalf("owner get: %v", err)
	}
	if _, err := repo.get(t.Context(), other, st.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another user's get: got %v, want ErrNotFound", err)
	}

	// The database itself refuses a statement for an account the user does not own.
	_, _, err := repo.insert(t.Context(), newStatement{AccountID: acc, UserID: other, Start: date("2025-01-01"), End: date("2025-01-31")})
	if err == nil {
		t.Fatal("insert for someone else's account succeeded")
	}
}

func TestOneLiveStatementPerRange(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	user := dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)

	first := insert(t, repo, user, acc, "2025-01-01", "2025-03-31")

	_, inserted, err := repo.insert(t.Context(), newStatement{AccountID: acc, UserID: user, Start: date("2025-01-01"), End: date("2025-03-31")})
	if err != nil || inserted {
		t.Fatalf("duplicate range: inserted=%v err=%v, want a silent conflict", inserted, err)
	}
	live, err := repo.liveForRange(t.Context(), acc, date("2025-01-01"), date("2025-03-31"))
	if err != nil || live.ID != first.ID {
		t.Fatalf("liveForRange = %v, %v; want the first statement", live.ID, err)
	}

	// A range one day different is a different statement.
	insert(t, repo, user, acc, "2025-01-01", "2025-03-30")

	// Once the first expires, its range is free again.
	makeReady(t, repo, first.ID, 0)
	if err := repo.markExpired(t.Context(), first.ID); err != nil {
		t.Fatal(err)
	}
	insert(t, repo, user, acc, "2025-01-01", "2025-03-31")
}

func TestIdempotencyKeyIsScopedToUser(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	alice, bob := dbtest.CreateUser(t, pool), dbtest.CreateUser(t, pool)
	aliceAcc, bobAcc := dbtest.CreateAccount(t, pool, alice), dbtest.CreateAccount(t, pool, bob)
	key := "retry-1"

	st, inserted, err := repo.insert(t.Context(), newStatement{AccountID: aliceAcc, UserID: alice, Start: date("2025-01-01"), End: date("2025-01-31"), IdempotencyKey: &key})
	if err != nil || !inserted {
		t.Fatalf("insert: %v %v", inserted, err)
	}
	got, err := repo.byIdempotencyKey(t.Context(), alice, key)
	if err != nil || got.ID != st.ID {
		t.Fatalf("byIdempotencyKey = %v, %v", got.ID, err)
	}
	if _, err := repo.byIdempotencyKey(t.Context(), bob, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob sees alice's key: %v", err)
	}
	if _, inserted, err := repo.insert(t.Context(), newStatement{AccountID: bobAcc, UserID: bob, Start: date("2025-01-01"), End: date("2025-01-31"), IdempotencyKey: &key}); err != nil || !inserted {
		t.Fatalf("bob cannot use the same key: %v %v", inserted, err)
	}
}

func TestClaimAndMarkReady(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	user := dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)
	st := insert(t, repo, user, acc, "2025-01-01", "2025-03-31")

	j, err := repo.claim(t.Context(), st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j.Attempts != 1 || j.AccountID != acc || j.UserID != user || j.HolderName != "Test User" || j.Currency != "ZAR" {
		t.Fatalf("unexpected job: %+v", j)
	}
	if _, err := repo.claim(t.Context(), st.ID); !errors.Is(err, errNotClaimable) {
		t.Fatalf("second claim: got %v, want errNotClaimable", err)
	}

	ok, err := repo.markReady(t.Context(), st.ID, "statements/x.pdf", 4321, 99, time.Hour)
	if err != nil || !ok {
		t.Fatalf("markReady: %v %v", ok, err)
	}
	got, err := repo.get(t.Context(), user, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusReady || *got.FileSize != 4321 || *got.S3Key != "statements/x.pdf" || *got.SourceMaxTransactionID != 99 {
		t.Fatalf("unexpected ready statement: %+v", got)
	}
	if d := time.Until(*got.ExpiresAt); d < 59*time.Minute || d > 61*time.Minute {
		t.Fatalf("expires in %v, want about an hour", d)
	}

	// Only a processing statement can be completed.
	if ok, err := repo.markReady(t.Context(), st.ID, "statements/x.pdf", 1, 1, time.Hour); err != nil || ok {
		t.Fatalf("markReady on a ready statement: ok=%v err=%v", ok, err)
	}
}

func TestReadyStatementPastExpiryReadsAsExpired(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	user := dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)
	st := insert(t, repo, user, acc, "2025-01-01", "2025-03-31")
	makeReady(t, repo, st.ID, 0)
	exec(t, pool, `UPDATE statements SET expires_at = now() - interval '1 second' WHERE id = $1`, st.ID)

	got, err := repo.get(t.Context(), user, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusExpired || rawStatus(t, pool, st.ID) != StatusReady {
		t.Fatalf("effective status %q, stored %q; want expired over ready", got.Status, rawStatus(t, pool, st.ID))
	}

	n, err := repo.expireReady(t.Context())
	if err != nil || n != 1 || rawStatus(t, pool, st.ID) != StatusExpired {
		t.Fatalf("expireReady: n=%d err=%v stored=%q", n, err, rawStatus(t, pool, st.ID))
	}
}

func TestHasNewerTransactions(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	user := dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)
	end := date("2025-03-31")

	dbtest.AddTransaction(t, pool, acc, date("2024-12-15"), "100.00")
	watermark := dbtest.AddTransaction(t, pool, acc, date("2025-02-10"), "-20.00")

	check := func(want bool) {
		t.Helper()
		got, err := repo.hasNewerTransactions(t.Context(), acc, end, watermark)
		if err != nil || got != want {
			t.Fatalf("hasNewerTransactions = %v, %v; want %v", got, err, want)
		}
	}
	check(false)

	// Later than the range: does not affect the statement.
	dbtest.AddTransaction(t, pool, acc, date("2025-04-01"), "5.00")
	check(false)

	// On the last day of the range, late in the day: the range is inclusive.
	dbtest.AddTransaction(t, pool, acc, end.Add(23*time.Hour), "5.00")
	check(true)
}

func TestHasNewerTransactionsCountsBackdatedBeforeRange(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	user := dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)
	watermark := dbtest.AddTransaction(t, pool, acc, date("2025-02-10"), "100.00")

	// Posted before the range starts, but after the PDF was built: it changes
	// the opening balance, so the PDF is stale.
	dbtest.AddTransaction(t, pool, acc, date("2024-06-01"), "1.00")
	newer, err := repo.hasNewerTransactions(t.Context(), acc, date("2025-03-31"), watermark)
	if err != nil || !newer {
		t.Fatalf("hasNewerTransactions = %v, %v; want true", newer, err)
	}
}

func TestRecentRequests(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	user := dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)

	old := insert(t, repo, user, acc, "2025-01-01", "2025-01-31")
	exec(t, pool, `UPDATE statements SET created_at = now() - interval '2 hours' WHERE id = $1`, old.ID)
	insert(t, repo, user, acc, "2025-02-01", "2025-02-28")
	insert(t, repo, user, acc, "2025-03-01", "2025-03-31")

	n, oldest, err := repo.recentRequests(t.Context(), user, time.Now().Add(-time.Hour))
	if err != nil || n != 2 || oldest == nil {
		t.Fatalf("recentRequests = %d, %v, %v; want 2 in the last hour", n, oldest, err)
	}
}

func TestDuePendingBacksOff(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	user := dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)

	fresh := insert(t, repo, user, acc, "2025-01-01", "2025-01-31")
	stuck := insert(t, repo, user, acc, "2025-02-01", "2025-02-28")
	exec(t, pool, `UPDATE statements SET created_at = now() - interval '20 seconds' WHERE id = $1`, stuck.ID)
	// One failed attempt: the next is due 30 seconds after it started.
	retrySoon := insert(t, repo, user, acc, "2025-03-01", "2025-03-31")
	exec(t, pool, `UPDATE statements SET attempts = 1, started_at = now() - interval '20 seconds' WHERE id = $1`, retrySoon.ID)
	retryNow := insert(t, repo, user, acc, "2025-04-01", "2025-04-30")
	exec(t, pool, `UPDATE statements SET attempts = 1, started_at = now() - interval '40 seconds' WHERE id = $1`, retryNow.ID)

	due, err := repo.duePending(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(due, func(a, b uuid.UUID) int { return compareUUID(a, b) })
	want := []uuid.UUID{stuck.ID, retryNow.ID}
	slices.SortFunc(want, func(a, b uuid.UUID) int { return compareUUID(a, b) })
	if !slices.Equal(due, want) {
		t.Fatalf("due = %v, want %v (not %v or %v)", due, want, fresh.ID, retrySoon.ID)
	}
}

func TestReclaimStale(t *testing.T) {
	pool := dbtest.New(t)
	repo := newRepository(pool)
	user := dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)
	const maxAttempts = 3

	retry := insert(t, repo, user, acc, "2025-01-01", "2025-01-31")
	giveUp := insert(t, repo, user, acc, "2025-02-01", "2025-02-28")
	recent := insert(t, repo, user, acc, "2025-03-01", "2025-03-31")
	exec(t, pool, `UPDATE statements SET status = 'processing', attempts = 1, started_at = now() - interval '11 minutes' WHERE id = $1`, retry.ID)
	exec(t, pool, `UPDATE statements SET status = 'processing', attempts = 3, started_at = now() - interval '11 minutes' WHERE id = $1`, giveUp.ID)
	exec(t, pool, `UPDATE statements SET status = 'processing', attempts = 1, started_at = now() WHERE id = $1`, recent.ID)

	n, err := repo.reclaimStale(t.Context(), 10*time.Minute, maxAttempts, "try again")
	if err != nil || n != 2 {
		t.Fatalf("reclaimStale = %d, %v; want 2", n, err)
	}
	if s := rawStatus(t, pool, retry.ID); s != StatusPending {
		t.Errorf("retry: %s, want pending", s)
	}
	if s := rawStatus(t, pool, giveUp.ID); s != StatusFailed {
		t.Errorf("out of attempts: %s, want failed", s)
	}
	if s := rawStatus(t, pool, recent.ID); s != StatusProcessing {
		t.Errorf("still running: %s, want processing", s)
	}
}

func compareUUID(a, b uuid.UUID) int {
	return slices.Compare(a[:], b[:])
}
