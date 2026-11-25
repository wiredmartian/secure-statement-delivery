package statement

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func date(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

// exec runs SQL that sets up a state the code under test would take longer to
// reach, such as backdating timestamps.
func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// rawStatus reads the stored status, not the effective one.
func rawStatus(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(t.Context(), `SELECT status FROM statements WHERE id = $1`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// insert creates a pending statement and fails the test if it was not created.
func insert(t *testing.T, repo *repository, userID, accountID uuid.UUID, start, end string) Statement {
	t.Helper()
	st, inserted, err := repo.insert(t.Context(), newStatement{
		AccountID: accountID, UserID: userID, Start: date(start), End: date(end),
	})
	if err != nil || !inserted {
		t.Fatalf("insert: inserted=%v err=%v", inserted, err)
	}
	return st
}

// makeReady takes a pending statement through claim and markReady, as a
// worker would.
func makeReady(t *testing.T, repo *repository, id uuid.UUID, watermark int64) {
	t.Helper()
	if _, err := repo.claim(t.Context(), id); err != nil {
		t.Fatalf("claim: %v", err)
	}
	ok, err := repo.markReady(t.Context(), id, "statements/test.pdf", 1234, watermark, 30*24*time.Hour)
	if err != nil || !ok {
		t.Fatalf("markReady: ok=%v err=%v", ok, err)
	}
}

// fakeQueue records enqueued IDs. With full set, it rejects everything.
type fakeQueue struct {
	mu   sync.Mutex
	ids  []uuid.UUID
	full bool
}

func (q *fakeQueue) Enqueue(id uuid.UUID) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.full {
		return false
	}
	q.ids = append(q.ids, id)
	return true
}

func (q *fakeQueue) enqueued() []uuid.UUID {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]uuid.UUID(nil), q.ids...)
}

// fakeStore keeps uploaded objects in memory and returns predictable URLs.
type fakeStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	putErr  error
}

func newFakeStore() *fakeStore { return &fakeStore{objects: map[string][]byte{}} }

func (s *fakeStore) Put(_ context.Context, key string, body io.Reader, size int64) error {
	if s.putErr != nil {
		return s.putErr
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if int64(len(b)) != size {
		return errors.New("fakeStore: size does not match body")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = b
	return nil
}

func (s *fakeStore) PresignGet(_ context.Context, key, filename string, ttl time.Duration) (string, error) {
	return "https://s3.test/" + key + "?filename=" + filename + "&ttl=" + ttl.String(), nil
}

func (s *fakeStore) object(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.objects[key]
	return bytes.Clone(b), ok
}
