// Package server builds the Gin engine and wires dependencies.
package server

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wiredmartian/secure-statement-delivery/internal/account"
	"github.com/wiredmartian/secure-statement-delivery/internal/auth"
	"github.com/wiredmartian/secure-statement-delivery/internal/config"
	"github.com/wiredmartian/secure-statement-delivery/internal/health"
	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
	"github.com/wiredmartian/secure-statement-delivery/internal/middleware"
	"github.com/wiredmartian/secure-statement-delivery/internal/statement"
	"github.com/wiredmartian/secure-statement-delivery/internal/storage"
	"github.com/wiredmartian/secure-statement-delivery/internal/user"
)

type Deps struct {
	Config config.Config
	Logger *slog.Logger
	DB     *pgxpool.Pool
	Store  *storage.S3
	Queue  statement.Enqueuer
}

// New returns a configured Gin engine with all routes registered.
func New(d Deps) (*gin.Engine, error) {
	r := gin.New()
	if err := r.SetTrustedProxies(d.Config.TrustedProxies); err != nil {
		return nil, fmt.Errorf("trusted proxies: %w", err)
	}
	r.HandleMethodNotAllowed = true
	r.Use(
		middleware.RequestID(),
		middleware.Logger(d.Logger),
		middleware.Recovery(d.Logger),
		middleware.SecurityHeaders(),
	)
	r.NoRoute(func(c *gin.Context) {
		httpx.Error(c, http.StatusNotFound, httpx.CodeNotFound, "route not found")
	})
	r.NoMethod(func(c *gin.Context) {
		httpx.Error(c, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
	})

	tokens := auth.NewTokenIssuer(d.Config.JWTSigningKey, d.Config.JWTIssuer, d.Config.AccessTokenTTL)
	h := handlers{
		tokens:  tokens,
		auth:    auth.NewHandler(auth.NewService(d.DB, tokens, d.Config.RefreshTokenTTL, d.Logger)),
		user:    user.NewHandler(user.NewRepository(d.DB)),
		account: account.NewHandler(account.NewRepository(d.DB)),
		statement: statement.NewHandler(statement.NewService(d.DB, d.Store, d.Queue, statement.Config{
			Retention:       d.Config.StatementRetention,
			RequestsPerHour: d.Config.StatementRequestsPerHour,
		}, d.Logger)),
		ready: health.Readiness(map[string]health.Pinger{"database": d.DB, "s3": d.Store}),
	}
	registerRoutes(r, h)
	return r, nil
}

type handlers struct {
	tokens    *auth.TokenIssuer
	auth      *auth.Handler
	user      *user.Handler
	account   *account.Handler
	statement *statement.Handler
	ready     gin.HandlerFunc
}
