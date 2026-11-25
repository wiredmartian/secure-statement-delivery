package database_test

import (
	"sync"
	"testing"

	"github.com/wiredmartian/secure-statement-delivery/internal/database"
	"github.com/wiredmartian/secure-statement-delivery/internal/database/dbtest"
)

func TestMigrate(t *testing.T) {
	pool, schema := dbtest.NewEmpty(t)
	ctx := t.Context()

	// Several instances starting at once must not trip over each other.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() { errs <- database.Migrate(ctx, pool) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent migrate: %v", err)
		}
	}

	entries, err := database.MigrationFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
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
		WHERE schemaname = $1 AND tablename IN
		  ('users','accounts','transactions','refresh_tokens','statements','download_audit','security_events')`,
		schema).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 7 {
		t.Fatalf("expected 7 application tables, found %d", tables)
	}

	// Running again is a no-op.
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatalf("second run: %v", err)
	}

	// The advisory lock must be released afterwards. Only this test's own
	// sessions are checked: other packages may be migrating at the same time.
	var held bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_locks l JOIN pg_stat_activity a USING (pid)
			WHERE l.locktype = 'advisory' AND l.objid = $1::bigint::oid AND a.application_name = $2)`,
		database.MigrationLockID, schema).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held {
		t.Fatal("advisory lock still held after Migrate returned")
	}
}
