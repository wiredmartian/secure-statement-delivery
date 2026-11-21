package account

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wiredmartian/secure-statement-delivery/internal/database"
)

// ErrNotFound covers both "does not exist" and "belongs to someone else".
var ErrNotFound = errors.New("account not found")

type Repository struct{ db database.DBTX }

func NewRepository(db database.DBTX) *Repository { return &Repository{db: db} }

const columns = `id, account_number, account_type, currency, status, opened_at`

func scan(row pgx.Row) (Account, error) {
	var a Account
	err := row.Scan(&a.ID, &a.AccountNumber, &a.AccountType, &a.Currency, &a.Status, &a.OpenedAt.Time)
	return a, err
}

// List returns the caller's accounts, oldest first.
func (r *Repository) List(ctx context.Context, userID uuid.UUID) ([]Account, error) {
	rows, err := r.db.Query(ctx, `SELECT `+columns+` FROM accounts WHERE user_id = $1 ORDER BY opened_at, id`, userID)
	if err != nil {
		return nil, fmt.Errorf("select accounts: %w", err)
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		a, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("scan account: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Get returns one account if, and only if, it belongs to userID.
func (r *Repository) Get(ctx context.Context, userID, accountID uuid.UUID) (Account, error) {
	a, err := scan(r.db.QueryRow(ctx, `SELECT `+columns+` FROM accounts WHERE id = $1 AND user_id = $2`, accountID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if err != nil {
		return Account{}, fmt.Errorf("select account: %w", err)
	}
	return a, nil
}
