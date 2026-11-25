package audit

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wiredmartian/secure-statement-delivery/internal/database/dbtest"
)

func TestDownloadsAreNewestFirstAndScopedToTheOwner(t *testing.T) {
	pool := dbtest.New(t)
	repo := NewRepository(pool)
	user, other := dbtest.CreateUser(t, pool), dbtest.CreateUser(t, pool)
	acc := dbtest.CreateAccount(t, pool, user)
	stmt := createStatement(t, pool, user, acc)

	expiries := []time.Time{
		time.Now().Add(5 * time.Minute).UTC().Truncate(time.Second),
		time.Now().Add(15 * time.Minute).UTC().Truncate(time.Second),
	}
	for _, exp := range expiries {
		if err := repo.RecordDownload(t.Context(), DownloadRecord{
			StatementID: stmt, AccountID: acc, UserID: user, LinkExpiresAt: exp,
			IP: "203.0.113.9", UserAgent: "agent",
		}); err != nil {
			t.Fatal(err)
		}
	}

	got, err := repo.Downloads(t.Context(), stmt, user, 100)
	if err != nil || len(got) != 2 {
		t.Fatalf("Downloads = %v, %v; want 2", got, err)
	}
	if !got[0].LinkExpiresAt.Equal(expiries[1]) {
		t.Errorf("newest first: got %v first, want %v", got[0].LinkExpiresAt, expiries[1])
	}
	if got[0].RequesterIP == nil || *got[0].RequesterIP != "203.0.113.9" || *got[0].UserAgent != "agent" {
		t.Errorf("unexpected entry: %+v", got[0])
	}

	if none, err := repo.Downloads(t.Context(), stmt, other, 100); err != nil || len(none) != 0 {
		t.Fatalf("another user sees %d downloads (err %v)", len(none), err)
	}
}

func TestRecordEventStoresUnusableClientDataAsNull(t *testing.T) {
	pool := dbtest.New(t)
	repo := NewRepository(pool)
	user := dbtest.CreateUser(t, pool)

	if err := repo.RecordEvent(t.Context(), Event{UserID: user, Type: EventLogout, IP: "not-an-ip"}); err != nil {
		t.Fatal(err)
	}
	var ip, ua *string
	var metadata string
	if err := pool.QueryRow(t.Context(),
		`SELECT host(ip_address), user_agent, metadata::text FROM security_events WHERE user_id = $1`, user).
		Scan(&ip, &ua, &metadata); err != nil {
		t.Fatal(err)
	}
	if ip != nil || ua != nil || metadata != "{}" {
		t.Fatalf("ip=%v ua=%v metadata=%s; want NULL, NULL, {}", ip, ua, metadata)
	}
}

func TestClientDataNormalisation(t *testing.T) {
	if got := ipArg("2001:db8::1"); got != "2001:db8::1" {
		t.Errorf("IPv6: %v", got)
	}
	if got := ipArg(""); got != nil {
		t.Errorf("empty IP: %v, want nil", got)
	}
	long := strings.Repeat("é", 600)
	if got, _ := userAgentArg(long).(string); len([]rune(got)) != 512 {
		t.Errorf("user agent kept %d runes, want 512", len([]rune(got)))
	}
	if got := userAgentArg("bad\xffbytes"); got != "badbytes" {
		t.Errorf("invalid UTF-8: %q", got)
	}
}

// createStatement inserts a ready statement directly; download_audit references it.
func createStatement(t *testing.T, pool *pgxpool.Pool, userID, accountID uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(t.Context(), `
		INSERT INTO statements (account_id, user_id, start_date, end_date, status, s3_key, file_size, expires_at)
		VALUES ($1, $2, '2025-01-01', '2025-01-31', 'ready', 'statements/x.pdf', 1, now() + interval '1 day')
		RETURNING id`, accountID, userID).Scan(&id)
	if err != nil {
		t.Fatalf("create statement: %v", err)
	}
	return id
}
