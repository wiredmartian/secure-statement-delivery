package user

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wiredmartian/secure-statement-delivery/internal/database"
)

var ErrNotFound = errors.New("user not found")

type Repository struct{ db database.DBTX }

func NewRepository(db database.DBTX) *Repository { return &Repository{db: db} }

func (r *Repository) Profile(ctx context.Context, id uuid.UUID) (Profile, error) {
	var p Profile
	err := r.db.QueryRow(ctx,
		`SELECT id, email, full_name, email_verified, created_at FROM users WHERE id = $1`, id).
		Scan(&p.ID, &p.Email, &p.FullName, &p.EmailVerified, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, fmt.Errorf("select profile: %w", err)
	}
	return p, nil
}
