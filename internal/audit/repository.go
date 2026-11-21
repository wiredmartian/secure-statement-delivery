package audit

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wiredmartian/secure-statement-delivery/internal/database"
)

type EventType string

const (
	EventLoginSucceeded     EventType = "login_succeeded"
	EventLoginFailed        EventType = "login_failed"
	EventAccountLocked      EventType = "account_locked"
	EventLogout             EventType = "logout"
	EventPasswordChanged    EventType = "password_changed"
	EventRefreshTokenReuse  EventType = "refresh_token_reuse"
	EventDownloadLinkIssued EventType = "download_link_issued"
	EventStatementDeleted   EventType = "statement_deleted"
)

// Event is one row of the security log behind GET /users/me/activity.
type Event struct {
	UserID    uuid.UUID
	Type      EventType
	IP        string
	UserAgent string
	Metadata  map[string]any
}

// DownloadRecord is written whenever a presigned link is issued.
type DownloadRecord struct {
	StatementID   uuid.UUID
	AccountID     uuid.UUID
	UserID        uuid.UUID
	LinkExpiresAt time.Time
	IP            string
	UserAgent     string
}

// Download is one entry in a statement's download history.
type Download struct {
	IssuedAt      time.Time `json:"issued_at"`
	LinkExpiresAt time.Time `json:"link_expires_at"`
	RequesterIP   *string   `json:"requester_ip"`
	UserAgent     *string   `json:"user_agent"`
}

type Repository struct{ db database.DBTX }

func NewRepository(db database.DBTX) *Repository { return &Repository{db: db} }

func (r *Repository) RecordEvent(ctx context.Context, e Event) error {
	metadata := e.Metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	_, err := r.db.Exec(ctx, `
		INSERT INTO security_events (user_id, event_type, ip_address, user_agent, metadata)
		VALUES ($1, $2, $3, $4, $5)`,
		e.UserID, string(e.Type), ipArg(e.IP), userAgentArg(e.UserAgent), metadata)
	if err != nil {
		return fmt.Errorf("insert security event: %w", err)
	}
	return nil
}

func (r *Repository) RecordDownload(ctx context.Context, d DownloadRecord) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO download_audit (statement_id, account_id, user_id, link_expires_at, requester_ip, user_agent)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		d.StatementID, d.AccountID, d.UserID, d.LinkExpiresAt, ipArg(d.IP), userAgentArg(d.UserAgent))
	if err != nil {
		return fmt.Errorf("insert download audit: %w", err)
	}
	return nil
}

// Downloads returns the most recent link issues for a statement owned by userID.
func (r *Repository) Downloads(ctx context.Context, statementID, userID uuid.UUID, limit int) ([]Download, error) {
	rows, err := r.db.Query(ctx, `
		SELECT issued_at, link_expires_at, host(requester_ip), user_agent
		FROM download_audit
		WHERE statement_id = $1 AND user_id = $2
		ORDER BY issued_at DESC, id DESC
		LIMIT $3`, statementID, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("select downloads: %w", err)
	}
	defer rows.Close()

	out := []Download{}
	for rows.Next() {
		var d Download
		if err := rows.Scan(&d.IssuedAt, &d.LinkExpiresAt, &d.RequesterIP, &d.UserAgent); err != nil {
			return nil, fmt.Errorf("scan download: %w", err)
		}
		d.IssuedAt, d.LinkExpiresAt = d.IssuedAt.UTC(), d.LinkExpiresAt.UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}

func ipArg(ip string) any {
	if addr, err := netip.ParseAddr(ip); err == nil {
		return addr.String()
	}
	return nil
}

func userAgentArg(ua string) any {
	ua = strings.ToValidUTF8(ua, "")
	if utf8.RuneCountInString(ua) > 512 {
		ua = string([]rune(ua)[:512])
	}
	if ua == "" {
		return nil
	}
	return ua
}
