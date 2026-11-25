// Package dbtest gives tests a migrated PostgreSQL schema of their own, plus
// a few fixtures. Tests that use it are skipped unless TEST_DATABASE_URL is set.
//
// Each call to New creates a uniquely named schema, runs the migrations in it
// and drops it when the test ends, so test packages can run in parallel
// against the same database without touching each other's data or anything
// else in that database.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wiredmartian/secure-statement-delivery/internal/database"
)

// New returns a pool whose connections use a fresh, migrated schema.
func New(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, _ := NewEmpty(t)
	if err := database.Migrate(t.Context(), pool); err != nil {
		t.Fatalf("migrate test schema: %v", err)
	}
	return pool
}

// NewEmpty returns a pool on a fresh, empty schema and the schema's name.
func NewEmpty(t testing.TB) (*pgxpool.Pool, string) {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping database test")
	}
	ctx := context.Background()

	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	schema := "test_" + hex.EncodeToString(b)

	admin, err := database.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close()
		t.Fatalf("create schema: %v", err)
	}

	pool, err := database.Connect(ctx, withSearchPath(t, base, schema))
	if err != nil {
		t.Fatalf("connect to test schema: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop test schema %s: %v", schema, err)
		}
		admin.Close()
	})
	return pool, schema
}

// withSearchPath adds search_path to the connection string, and names the
// connections after the schema so tests can find their own sessions. pgx
// sends unknown parameters to the server as session settings.
func withSearchPath(t testing.TB, base, schema string) string {
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("TEST_DATABASE_URL is not a valid URL")
	}
	q := u.Query()
	q.Set("search_path", schema)
	q.Set("application_name", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// CreateUser inserts a user with a random email and returns its ID. The
// password hash is a placeholder, so the user cannot log in.
func CreateUser(t testing.TB, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(t.Context(),
		`INSERT INTO users (email, password_hash, full_name) VALUES ($1, 'x', 'Test User') RETURNING id`,
		uuid.NewString()+"@example.com").Scan(&id)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return id
}

// CreateAccount inserts a current account in ZAR with a random number.
func CreateAccount(t testing.TB, pool *pgxpool.Pool, userID uuid.UUID) uuid.UUID {
	t.Helper()
	n, err := rand.Int(rand.Reader, big.NewInt(1e10))
	if err != nil {
		t.Fatal(err)
	}
	var id uuid.UUID
	err = pool.QueryRow(t.Context(), `
		INSERT INTO accounts (user_id, account_number, account_type, currency, opened_at)
		VALUES ($1, $2, 'current', 'ZAR', '2020-01-01') RETURNING id`,
		userID, fmt.Sprintf("62%010d", n.Int64())).Scan(&id)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	return id
}

// AddTransaction posts amount (a decimal string such as "-12.50") at the given
// time, with balance_after continuing the account's running balance, and
// returns the transaction ID.
func AddTransaction(t testing.TB, pool *pgxpool.Pool, accountID uuid.UUID, at time.Time, amount string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(t.Context(), `
		INSERT INTO transactions (account_id, posted_at, description, amount, balance_after)
		SELECT $1, $2, 'Test transaction', $3::numeric,
		       $3::numeric + COALESCE((SELECT balance_after FROM transactions
		                               WHERE account_id = $1 ORDER BY posted_at DESC, id DESC LIMIT 1), 0)
		RETURNING id`, accountID, at, amount).Scan(&id)
	if err != nil {
		t.Fatalf("add transaction: %v", err)
	}
	return id
}
