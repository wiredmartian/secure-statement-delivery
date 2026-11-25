package account

import (
	"errors"
	"testing"

	"github.com/wiredmartian/secure-statement-delivery/internal/database/dbtest"
)

func TestRepositoryOnlyReturnsTheOwnersAccounts(t *testing.T) {
	pool := dbtest.New(t)
	repo := NewRepository(pool)
	alice, bob := dbtest.CreateUser(t, pool), dbtest.CreateUser(t, pool)
	a1, a2 := dbtest.CreateAccount(t, pool, alice), dbtest.CreateAccount(t, pool, alice)
	b1 := dbtest.CreateAccount(t, pool, bob)

	list, err := repo.List(t.Context(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("alice has %d accounts, want 2", len(list))
	}
	for _, a := range list {
		if a.ID != a1 && a.ID != a2 {
			t.Fatalf("alice's list includes %s", a.ID)
		}
		if a.Currency != "ZAR" || a.AccountType != "current" || a.Status != "active" || a.OpenedAt.IsZero() {
			t.Fatalf("unexpected account: %+v", a)
		}
	}

	if _, err := repo.Get(t.Context(), alice, a1); err != nil {
		t.Fatalf("own account: %v", err)
	}
	if _, err := repo.Get(t.Context(), alice, b1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("someone else's account: got %v, want ErrNotFound", err)
	}

	empty, err := repo.List(t.Context(), dbtest.CreateUser(t, pool))
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("user without accounts: %v, %v; want an empty, non-nil list", empty, err)
	}
}
