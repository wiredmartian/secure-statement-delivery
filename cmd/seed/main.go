// Command seed creates the demo user, accounts and transactions.
//
//	go run ./cmd/seed          seed, unless the demo user already exists
//	go run ./cmd/seed -reset   delete the demo user's data and seed again
//
// It reads DATABASE_URL (from the environment or .env / .env.development) and
// applies pending migrations first, so it works on an empty database.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/wiredmartian/secure-statement-delivery/internal/config"
	"github.com/wiredmartian/secure-statement-delivery/internal/database"
	"github.com/wiredmartian/secure-statement-delivery/internal/seed"
)

func main() {
	reset := flag.Bool("reset", false, "delete the demo user and everything it owns, then seed again")
	flag.Parse()

	if err := run(*reset); err != nil {
		slog.Error("seed failed", "error", err)
		os.Exit(1)
	}
}

func run(reset bool) error {
	if err := config.LoadEnvFiles(); err != nil {
		return err
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	pool, err := database.Connect(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := database.Migrate(ctx, pool); err != nil {
		return err
	}

	started := time.Now()
	res, err := seed.Run(ctx, pool, seed.Options{Reset: reset})
	if errors.Is(err, seed.ErrAlreadySeeded) {
		fmt.Printf("The demo user %s already exists (id %s). Nothing changed.\n", seed.DemoEmail, res.UserID)
		fmt.Println("Run with -reset to delete its data and seed again.")
		return nil
	}
	if err != nil {
		return err
	}

	fmt.Printf("Seeded in %s.\n\n", time.Since(started).Round(time.Millisecond))
	fmt.Println("Demo user")
	fmt.Printf("  email     %s\n  password  %s\n  name      %s\n\n", seed.DemoEmail, seed.DemoPassword, seed.DemoName)
	fmt.Println("Accounts")
	for _, a := range res.Accounts {
		fmt.Printf("  %s  %-8s %s  %6d transactions  %s to %s  balance %s %s\n",
			a.ID, a.Type, a.Number, a.Transactions,
			a.FirstPostedAt.Format(time.DateOnly), a.LastPostedAt.Format(time.DateOnly), a.Balance, a.Currency)
	}

	base := "http://localhost" + port()
	end := time.Now().UTC().Format(time.DateOnly)
	start := time.Now().UTC().AddDate(0, -3, 1).Format(time.DateOnly)
	fmt.Printf(`
Try it
  TOKEN=$(curl -s %[1]s/api/v1/auth/login -H 'Content-Type: application/json' \
    -d '{"email":"%[2]s","password":"%[3]s"}' | jq -r .access_token)

  curl -s %[1]s/api/v1/accounts -H "Authorization: Bearer $TOKEN" | jq

  curl -s %[1]s/api/v1/statements -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"account_id":"%[4]s","start_date":"%[5]s","end_date":"%[6]s"}' | jq
`, base, seed.DemoEmail, seed.DemoPassword, res.Accounts[0].ID, start, end)
	return nil
}

// port returns ":8080"-style suffix from HTTP_ADDR for the example commands.
func port() string {
	addr := os.Getenv("HTTP_ADDR")
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		return addr[i:]
	}
	return ":8080"
}
