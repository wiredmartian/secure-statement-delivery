// Package seed inserts a demo user with bank accounts and a realistic,
// reproducible transaction history, so the API can be tried immediately.
//
// The data is generated from a fixed random seed: every run produces the
// same accounts and transactions (relative to the day it runs).
package seed

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wiredmartian/secure-statement-delivery/internal/auth"
)

// Demo credentials. They are documented so reviewers can log in straight away.
const (
	DemoEmail    = "demo@example.com"
	DemoPassword = "correct-horse-statement-42"
	DemoName     = "Alex Morgan"
)

// historyYears matches the longest date range a statement may cover.
const historyYears = 3

// ErrAlreadySeeded is returned when the demo user exists and reset was not requested.
var ErrAlreadySeeded = errors.New("demo user already exists")

type Options struct {
	// Reset deletes the demo user and everything it owns before seeding.
	Reset bool
	// Now anchors the generated history; zero means time.Now().
	Now time.Time
}

// Account summarises one seeded account.
type Account struct {
	ID            uuid.UUID
	Number        string
	Type          string
	Currency      string
	Transactions  int
	FirstPostedAt time.Time
	LastPostedAt  time.Time
	Balance       string
}

type Result struct {
	UserID   uuid.UUID
	Accounts []Account
}

// Run seeds the demo data in a single transaction: either all of it is
// written or none of it.
func Run(ctx context.Context, pool *pgxpool.Pool, opts Options) (Result, error) {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC().Truncate(time.Second)

	hash, err := auth.HashPassword(DemoPassword)
	if err != nil {
		return Result{}, err
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	var existing uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM users WHERE lower(email) = lower($1)`, DemoEmail).Scan(&existing)
	switch {
	case err == nil && !opts.Reset:
		return Result{UserID: existing}, ErrAlreadySeeded
	case err == nil:
		if err := deleteUser(ctx, tx, existing); err != nil {
			return Result{}, err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return Result{}, fmt.Errorf("look up demo user: %w", err)
	}

	var res Result
	if err := tx.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, full_name, email_verified)
		VALUES ($1, $2, $3, true) RETURNING id`, DemoEmail, hash, DemoName).Scan(&res.UserID); err != nil {
		return Result{}, fmt.Errorf("insert user: %w", err)
	}

	rng := rand.New(rand.NewPCG(20261121, 42))
	historyStart := dateOf(now).AddDate(-historyYears, 0, -7) // a little before the earliest allowed range

	for _, spec := range []accountSpec{
		{number: "62000000001", kind: "current", openedAt: historyStart.AddDate(-1, 0, 0), generate: currentAccount},
		{number: "62000000002", kind: "savings", openedAt: historyStart.AddDate(0, -6, 0), generate: savingsAccount},
		{number: "62000000003", kind: "credit", openedAt: historyStart.AddDate(0, -2, 0), generate: creditCard},
	} {
		acc, err := seedAccount(ctx, tx, res.UserID, spec, historyStart, now, rng)
		if err != nil {
			return Result{}, err
		}
		res.Accounts = append(res.Accounts, acc)
	}

	if err := tx.Commit(ctx); err != nil {
		return Result{}, fmt.Errorf("commit: %w", err)
	}
	return res, nil
}

// deleteUser removes the demo user and everything that references it, in
// foreign-key order. PDFs already uploaded to S3 are not removed here; the
// bucket's lifecycle rule expires them.
func deleteUser(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	for _, q := range []string{
		`DELETE FROM download_audit WHERE user_id = $1`,
		`DELETE FROM statements WHERE user_id = $1`,
		`DELETE FROM accounts WHERE user_id = $1`, // cascades to transactions
		`DELETE FROM users WHERE id = $1`,         // cascades to refresh_tokens and security_events
	} {
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return fmt.Errorf("reset demo user: %w", err)
		}
	}
	return nil
}

type accountSpec struct {
	number   string
	kind     string
	openedAt time.Time
	generate func(g *generator)
}

// txn is one generated transaction; amounts are in cents.
type txn struct {
	at          time.Time
	description string
	cents       int64
}

type generator struct {
	rng      *rand.Rand
	start    time.Time // first day of generated activity
	now      time.Time
	openedAt time.Time
	out      []txn
}

func (g *generator) add(at time.Time, description string, cents int64) {
	if cents == 0 || at.After(g.now) {
		return
	}
	g.out = append(g.out, txn{at: at, description: description, cents: cents})
}

// at returns a random time on the given day, between 07:00 and 21:59 UTC.
func (g *generator) at(day time.Time) time.Time {
	return day.Add(time.Duration(7*3600+g.rng.IntN(15*3600)) * time.Second)
}

// between returns a random amount in cents in [min, max] rand.
func (g *generator) between(minRand, maxRand int) int64 {
	return int64(minRand*100 + g.rng.IntN((maxRand-minRand)*100+1))
}

func (g *generator) days(fn func(day time.Time)) {
	for day := g.start; !day.After(g.now); day = day.AddDate(0, 0, 1) {
		fn(day)
	}
}

// generate returns the account's transactions in posting order.
func generate(spec accountSpec, start, now time.Time, rng *rand.Rand) []txn {
	g := &generator{rng: rng, start: start, now: now, openedAt: spec.openedAt}
	spec.generate(g)
	sort.SliceStable(g.out, func(i, j int) bool { return g.out[i].at.Before(g.out[j].at) })
	return g.out
}

func seedAccount(ctx context.Context, tx pgx.Tx, userID uuid.UUID, spec accountSpec, start, now time.Time, rng *rand.Rand) (Account, error) {
	acc := Account{Number: spec.number, Type: spec.kind, Currency: "ZAR"}
	if err := tx.QueryRow(ctx, `
		INSERT INTO accounts (user_id, account_number, account_type, currency, status, opened_at)
		VALUES ($1, $2, $3, $4, 'active', $5) RETURNING id`,
		userID, spec.number, spec.kind, acc.Currency, spec.openedAt).Scan(&acc.ID); err != nil {
		return Account{}, fmt.Errorf("insert account %s: %w", spec.number, err)
	}

	txns := generate(spec, start, now, rng)

	// Running balance, so every statement's opening and closing balances reconcile.
	rows := make([][]any, len(txns))
	var balance int64
	for i, t := range txns {
		balance += t.cents
		rows[i] = []any{acc.ID, t.at, t.description, numeric(t.cents), numeric(balance)}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"transactions"},
		[]string{"account_id", "posted_at", "description", "amount", "balance_after"},
		pgx.CopyFromRows(rows)); err != nil {
		return Account{}, fmt.Errorf("insert transactions for %s: %w", spec.number, err)
	}

	acc.Transactions = len(txns)
	if len(txns) > 0 {
		acc.FirstPostedAt, acc.LastPostedAt = txns[0].at, txns[len(txns)-1].at
	}
	acc.Balance = formatCents(balance)
	return acc, nil
}

// Every account gets 25,000 to 50,000 transactions over the three years
// (roughly 23 to 45 a day), so statement generation can be measured at volume.

// currentAccount is a busy small-business account: about 35 transactions a day.
func currentAccount(g *generator) {
	g.add(g.openedAt.Add(9*time.Hour), "Opening deposit", 75_000_00)
	g.days(func(day time.Time) {
		if day.Day() == 1 {
			g.add(g.at(day), "Office rent – Sandton Business Park", -18_500_00)
		}
		if day.Day() == 28 {
			g.add(day.Add(20*time.Hour), "Monthly account fee", -295_00)
		}
		n := 25 + g.rng.IntN(21) // 25–45 a day
		for range n {
			switch r := g.rng.IntN(100); {
			case r < 58:
				m := merchants[g.rng.IntN(len(merchants))]
				g.add(g.at(day), "Card purchase – "+m, -g.between(25, 1_100))
			case r < 84:
				g.add(g.at(day), fmt.Sprintf("Payment received – INV-%06d", g.rng.IntN(1_000_000)), g.between(400, 6_500))
			case r < 95:
				s := suppliers[g.rng.IntN(len(suppliers))]
				g.add(g.at(day), "EFT payment – "+s, -g.between(300, 6_000))
			default:
				g.add(g.at(day), "ATM withdrawal – "+atms[g.rng.IntN(len(atms))], -int64((1+g.rng.IntN(20))*100_00))
			}
		}
	})
}

// savingsAccount saves the round-up of every card purchase on the linked
// current account (about 30 a day), plus a monthly transfer in, monthly
// interest and the odd withdrawal. Its balance never goes negative.
func savingsAccount(g *generator) {
	g.add(g.openedAt.Add(10*time.Hour), "Opening deposit", 10_000_00)
	balance := int64(10_000_00)
	g.days(func(day time.Time) {
		n := 22 + g.rng.IntN(17) // 22–38 round-ups a day
		for range n {
			amt := int64(1 + g.rng.IntN(999)) // R0.01–R9.99
			balance += amt
			g.add(g.at(day), "Round-up – "+merchants[g.rng.IntN(len(merchants))], amt)
		}
		switch day.Day() {
		case 26:
			amt := g.between(1_500, 5_000)
			balance += amt
			g.add(day.Add(8*time.Hour), "Transfer from current account", amt)
		case 28:
			interest := balance * 65 / 10_000 // about 7.8% a year, paid monthly
			balance += interest
			g.add(day.Add(23*time.Hour), "Interest", interest)
		}
		if g.rng.IntN(20) == 0 && balance > 5_000_00 {
			amt := min(g.between(500, 4_000), balance-1_000_00)
			balance -= amt
			g.add(g.at(day), "Transfer to current account", -amt)
		}
	})
}

// creditCard is a company card used by several employees: about 32
// purchases a day and a monthly repayment, so its balance is usually
// negative (money owed).
func creditCard(g *generator) {
	var owed int64
	g.days(func(day time.Time) {
		n := 25 + g.rng.IntN(16) // 25–40 a day
		for range n {
			amt := g.between(15, 900)
			owed += amt
			g.add(g.at(day), "Card purchase – "+merchants[g.rng.IntN(len(merchants))], -amt)
		}
		if g.rng.IntN(25) == 0 {
			amt := g.between(50, 600)
			owed -= amt
			g.add(g.at(day), "Refund – "+merchants[g.rng.IntN(len(merchants))], amt)
		}
		if day.Day() == 5 && owed > 0 {
			pay := owed * int64(70+g.rng.IntN(31)) / 100 // pays 70–100% of the balance
			owed -= pay
			g.add(day.Add(9*time.Hour), "Payment received – thank you", pay)
		}
		if day.Day() == 20 && owed > 0 {
			interest := owed * 175 / 10_000
			owed += interest
			g.add(day.Add(23*time.Hour), "Interest charged", -interest)
		}
	})
}

var merchants = []string{
	"Woolworths Sandton City", "Checkers Rosebank", "Pick n Pay Hyde Park", "Engen Rivonia",
	"Shell Bryanston", "Uber trip", "Uber Eats", "Takealot.com", "Vida e Caffè", "Mugg & Bean",
	"Dis-Chem Pharmacy", "Clicks", "Builders Warehouse", "Makro Woodmead", "Spur Steak Ranch",
	"Netflix", "Spotify", "Apple.com/bill", "Google Workspace", "Amazon Web Services",
	"Microsoft 365", "Takealot Office Supplies", "Incredible Connection", "FlySafair",
	"Gautrain", "City Lodge Hotel", "Steers", "Nando's", "Kauai", "Seattle Coffee Co",
}

var suppliers = []string{
	"Acme Packaging (Pty) Ltd", "Bidvest Office", "Eskom prepaid electricity",
	"City of Johannesburg rates", "Vodacom Business", "Afrihost fibre", "Discovery Insure",
	"SARS VAT payment", "Payroll – staff salaries", "Courier Guy", "Sage Accounting",
	"Mr Delivery logistics", "Printing.co.za", "Cleaning Services SA",
}

var atms = []string{"Sandton City", "Rosebank Mall", "OR Tambo Airport", "Melrose Arch", "Fourways Mall"}

func numeric(cents int64) pgtype.Numeric {
	return pgtype.Numeric{Int: big.NewInt(cents), Exp: -2, Valid: true}
}

func formatCents(c int64) string {
	sign := ""
	if c < 0 {
		sign, c = "-", -c
	}
	return fmt.Sprintf("%s%d.%02d", sign, c/100, c%100)
}

func dateOf(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
