package account

import (
	"github.com/google/uuid"

	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
)

type Account struct {
	ID            uuid.UUID  `json:"id"`
	AccountNumber string     `json:"account_number"`
	AccountType   string     `json:"account_type"`
	Currency      string     `json:"currency"`
	Status        string     `json:"status"`
	OpenedAt      httpx.Date `json:"opened_at"`
}
