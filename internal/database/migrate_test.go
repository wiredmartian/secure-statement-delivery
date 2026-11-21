package database

import (
	"context"
	"os"
	"sync"
	"testing"
)

// TestMigrate needs a disposable PostgreSQL database; it is skipped unless
// TEST_DATABASE_URL is set. It drops and recreates the public schema.
//
//	TEST_DATABASE_URL=postgres://postgres@localhost:5432/test?sslmode=disable go test ./internal/database
func TestMigrate(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}

	// Several instances starting at once must not trip over each other.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() { errs <- Migrate(ctx, pool) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent migrate: %v", err)
		}
	}

	entries, _ := migrationFS.ReadDir("migrations")
	var recorded int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != len(entries) {
		t.Fatalf("recorded %d migrations, embedded %d", recorded, len(entries))
	}

	var tables int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_tables
		WHERE schemaname = 'public' AND tablename IN
		  ('users','accounts','transactions','refresh_tokens','statements','download_audit','security_events')`).
		Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 7 {
		t.Fatalf("expected 7 application tables, found %d", tables)
	}

	// Running again is a no-op.
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second run: %v", err)
	}

	// The advisory lock must be released afterwards.
	var held bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND objid = $1::bigint::oid)`,
		migrationLockID).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held {
		t.Fatal("advisory lock still held after Migrate returned")
	}
}
