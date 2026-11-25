package statement

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wiredmartian/secure-statement-delivery/internal/database/dbtest"
)

type serviceFixture struct {
	pool  *pgxpool.Pool
	svc   *Service
	repo  *repository
	store *fakeStore
	queue *fakeQueue
	user  uuid.UUID
	acc   uuid.UUID
}

func newServiceFixture(t *testing.T, requestsPerHour int) serviceFixture {
	t.Helper()
	pool := dbtest.New(t)
	f := serviceFixture{pool: pool, repo: newRepository(pool), store: newFakeStore(), queue: &fakeQueue{}}
	f.svc = NewService(pool, f.store, f.queue, Config{RequestsPerHour: requestsPerHour}, discard)
	f.user = dbtest.CreateUser(t, pool)
	f.acc = dbtest.CreateAccount(t, pool, f.user)
	return f
}

func (f serviceFixture) request(t *testing.T, start, end, key string) (Statement, error) {
	t.Helper()
	return f.svc.Request(t.Context(), f.user, RequestInput{
		AccountID: f.acc, StartDate: date(start), EndDate: date(end), IdempotencyKey: key,
	})
}

func (f serviceFixture) mustRequest(t *testing.T, start, end string) Statement {
	t.Helper()
	st, err := f.request(t, start, end, "")
	if err != nil {
		t.Fatalf("request %s..%s: %v", start, end, err)
	}
	return st
}

// currentWatermark is the highest transaction ID, as a worker would record it.
func (f serviceFixture) currentWatermark(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE(max(id), 0) FROM transactions`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRequestQueuesNewStatementAndReusesIt(t *testing.T) {
	f := newServiceFixture(t, 30)

	first := f.mustRequest(t, "2025-01-01", "2025-03-31")
	if first.Status != StatusPending || !first.InFlight() {
		t.Fatalf("new statement status %q, want pending", first.Status)
	}
	again := f.mustRequest(t, "2025-01-01", "2025-03-31")
	if again.ID != first.ID {
		t.Fatal("a second request for the same range created another statement")
	}
	if got := f.queue.enqueued(); len(got) != 1 || got[0] != first.ID {
		t.Fatalf("enqueued %v, want only %v", got, first.ID)
	}
}

func TestRequestRegeneratesWhenTheLedgerChanges(t *testing.T) {
	f := newServiceFixture(t, 30)
	dbtest.AddTransaction(t, f.pool, f.acc, date("2025-02-01"), "100.00")

	first := f.mustRequest(t, "2025-01-01", "2025-03-31")
	makeReady(t, f.repo, first.ID, f.currentWatermark(t))

	if again := f.mustRequest(t, "2025-01-01", "2025-03-31"); again.ID != first.ID || again.Status != StatusReady {
		t.Fatalf("up-to-date ready statement not reused: %v %s", again.ID, again.Status)
	}

	dbtest.AddTransaction(t, f.pool, f.acc, date("2025-03-15"), "-25.00")
	fresh := f.mustRequest(t, "2025-01-01", "2025-03-31")
	if fresh.ID == first.ID || fresh.Status != StatusPending {
		t.Fatalf("stale statement reused: %v %s", fresh.ID, fresh.Status)
	}
	if s := rawStatus(t, f.pool, first.ID); s != StatusExpired {
		t.Fatalf("old statement is %s, want expired", s)
	}
}

func TestRequestRegeneratesAfterExpiry(t *testing.T) {
	f := newServiceFixture(t, 30)
	first := f.mustRequest(t, "2025-01-01", "2025-03-31")
	makeReady(t, f.repo, first.ID, 0)
	exec(t, f.pool, `UPDATE statements SET expires_at = now() - interval '1 second' WHERE id = $1`, first.ID)

	if fresh := f.mustRequest(t, "2025-01-01", "2025-03-31"); fresh.ID == first.ID {
		t.Fatal("expired statement reused")
	}
}

func TestRequestRejectsInvalidInput(t *testing.T) {
	f := newServiceFixture(t, 30)
	other := dbtest.CreateUser(t, f.pool)
	othersAccount := dbtest.CreateAccount(t, f.pool, other)

	_, err := f.svc.Request(t.Context(), f.user, RequestInput{AccountID: othersAccount, StartDate: date("2025-01-01"), EndDate: date("2025-01-31")})
	if !errors.Is(err, ErrAccountNotFound) {
		t.Errorf("someone else's account: got %v, want ErrAccountNotFound", err)
	}

	var ve *ValidationError
	if _, err := f.request(t, "2020-01-01", "2025-01-31", ""); !errors.As(err, &ve) || ve.Field != "start_date" {
		t.Errorf("range over 3 years: got %v, want a start_date validation error", err)
	}
	future := time.Now().UTC().AddDate(0, 0, 2).Format(time.DateOnly)
	if _, err := f.request(t, "2025-01-01", future, ""); !errors.As(err, &ve) || ve.Field != "end_date" {
		t.Errorf("future end date: got %v, want an end_date validation error", err)
	}
	if got := f.queue.enqueued(); len(got) != 0 {
		t.Errorf("rejected requests queued %v", got)
	}
}

func TestRequestIdempotencyKey(t *testing.T) {
	f := newServiceFixture(t, 30)

	first, err := f.request(t, "2025-01-01", "2025-03-31", "key-1")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := f.request(t, "2025-01-01", "2025-03-31", "key-1")
	if err != nil || replay.ID != first.ID {
		t.Fatalf("replay = %v, %v; want the first statement", replay.ID, err)
	}
	if _, err := f.request(t, "2025-01-01", "2025-03-30", "key-1"); !errors.Is(err, ErrIdempotencyKeyReused) {
		t.Fatalf("same key, different range: got %v, want ErrIdempotencyKeyReused", err)
	}
}

func TestRequestRateLimitCountsOnlyNewStatements(t *testing.T) {
	f := newServiceFixture(t, 2)
	f.mustRequest(t, "2025-01-01", "2025-01-31")
	f.mustRequest(t, "2025-02-01", "2025-02-28")

	var rl *RateLimitError
	if _, err := f.request(t, "2025-03-01", "2025-03-31", ""); !errors.As(err, &rl) {
		t.Fatalf("third new statement: got %v, want RateLimitError", err)
	}
	if rl.RetryAfter <= 0 || rl.RetryAfter > time.Hour {
		t.Fatalf("RetryAfter = %v", rl.RetryAfter)
	}
	// Asking again for an existing range is free.
	if _, err := f.request(t, "2025-01-01", "2025-01-31", ""); err != nil {
		t.Fatalf("reused statement was rate limited: %v", err)
	}
}

func TestIssueDownloadLink(t *testing.T) {
	f := newServiceFixture(t, 30)
	meta := RequestMeta{IP: "203.0.113.7", UserAgent: "test-agent"}
	st := f.mustRequest(t, "2025-01-01", "2025-03-31")

	if _, err := f.svc.IssueDownloadLink(t.Context(), f.user, st.ID, 5*time.Minute, meta); !errors.Is(err, ErrNotReady) {
		t.Fatalf("pending statement: got %v, want ErrNotReady", err)
	}

	makeReady(t, f.repo, st.ID, 0)
	other := dbtest.CreateUser(t, f.pool)
	if _, err := f.svc.IssueDownloadLink(t.Context(), other, st.ID, 5*time.Minute, meta); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another user's statement: got %v, want ErrNotFound", err)
	}

	link, err := f.svc.IssueDownloadLink(t.Context(), f.user, st.ID, 5*time.Minute, meta)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(link.URL, "statement_2025-01-01_to_2025-03-31.pdf") {
		t.Errorf("URL %q does not name the download after the period", link.URL)
	}
	if d := time.Until(link.ExpiresAt); d < 4*time.Minute || d > 5*time.Minute {
		t.Errorf("link expires in %v, want about 5 minutes", d)
	}

	history, err := f.svc.Downloads(t.Context(), f.user, st.ID)
	if err != nil || len(history) != 1 {
		t.Fatalf("download history = %v, %v; want one entry", history, err)
	}
	if h := history[0]; h.RequesterIP == nil || *h.RequesterIP != meta.IP || !h.LinkExpiresAt.Equal(link.ExpiresAt) {
		t.Errorf("unexpected audit entry: %+v", h)
	}

	exec(t, f.pool, `UPDATE statements SET expires_at = now() - interval '1 second' WHERE id = $1`, st.ID)
	var gone *GoneError
	if _, err := f.svc.IssueDownloadLink(t.Context(), f.user, st.ID, 5*time.Minute, meta); !errors.As(err, &gone) {
		t.Fatalf("expired statement: got %v, want GoneError", err)
	}
}

func TestGenerateRendersPDFAndMarksReady(t *testing.T) {
	f := newServiceFixture(t, 30)
	dbtest.AddTransaction(t, f.pool, f.acc, date("2024-12-20"), "1000.00") // opening balance
	dbtest.AddTransaction(t, f.pool, f.acc, date("2025-01-05"), "-250.50")
	last := dbtest.AddTransaction(t, f.pool, f.acc, date("2025-02-10"), "120.00")
	dbtest.AddTransaction(t, f.pool, f.acc, date("2025-04-02"), "-5.00") // after the range
	st := f.mustRequest(t, "2025-01-01", "2025-03-31")

	gen := NewGenerator(f.pool, f.store, GeneratorConfig{BankName: "Test Bank", Retention: time.Hour, MaxAttempts: 3}, discard)
	if err := gen.Generate(t.Context(), st.ID); err != nil {
		t.Fatal(err)
	}

	got, err := f.repo.get(t.Context(), f.user, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusReady {
		t.Fatalf("status %s, want ready", got.Status)
	}
	// The watermark covers everything up to the end of the range, including
	// transactions before it, but not the one after it.
	if *got.SourceMaxTransactionID != last {
		t.Errorf("watermark %d, want %d", *got.SourceMaxTransactionID, last)
	}
	body, ok := f.store.object(*got.S3Key)
	if !ok {
		t.Fatalf("nothing uploaded at %s", *got.S3Key)
	}
	if !bytes.HasPrefix(body, []byte("%PDF-")) || int64(len(body)) != *got.FileSize {
		t.Errorf("upload is not the recorded PDF: %d bytes, file_size %d", len(body), *got.FileSize)
	}
	if want := "statements/" + f.user.String() + "/" + f.acc.String() + "/" + st.ID.String() + ".pdf"; *got.S3Key != want {
		t.Errorf("key %s, want %s", *got.S3Key, want)
	}

	// Running the job again (e.g. a duplicate delivery) does nothing.
	if err := gen.Generate(t.Context(), st.ID); err != nil {
		t.Fatalf("second run: %v", err)
	}
}

func TestGenerateRetriesThenFails(t *testing.T) {
	f := newServiceFixture(t, 30)
	f.store.putErr = errors.New("s3 unavailable")
	st := f.mustRequest(t, "2025-01-01", "2025-03-31")
	gen := NewGenerator(f.pool, f.store, GeneratorConfig{BankName: "Test Bank", Retention: time.Hour, MaxAttempts: 2}, discard)

	if err := gen.Generate(t.Context(), st.ID); err == nil {
		t.Fatal("expected an error from the failed upload")
	}
	if s := rawStatus(t, f.pool, st.ID); s != StatusPending {
		t.Fatalf("after attempt 1: %s, want pending for a retry", s)
	}

	_ = gen.Generate(t.Context(), st.ID)
	got, err := f.repo.get(t.Context(), f.user, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusFailed || got.ErrorMessage == nil || *got.ErrorMessage != failedMessage {
		t.Fatalf("after the last attempt: %s %v, want failed with the customer message", got.Status, got.ErrorMessage)
	}
}
