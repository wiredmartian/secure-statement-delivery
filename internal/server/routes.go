package server

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/wiredmartian/secure-statement-delivery/internal/auth"
	"github.com/wiredmartian/secure-statement-delivery/internal/health"
	"github.com/wiredmartian/secure-statement-delivery/internal/middleware"
)

func registerRoutes(r *gin.Engine, h handlers) {
	r.GET("/health", health.Liveness)
	r.GET("/health/ready", h.ready)

	v1 := r.Group("/api/v1")

	// Public. Per-IP limits: strict on credential endpoints, looser on refresh.
	public := v1.Group("/auth")
	public.POST("/register", middleware.PerIP(time.Minute, 5), h.auth.Register)
	public.POST("/login", middleware.PerIP(6*time.Second, 10), h.auth.Login)
	public.POST("/refresh", middleware.PerIP(time.Second, 20), h.auth.Refresh)

	// Authenticated.
	authed := v1.Group("", auth.RequireAuth(h.tokens))
	authed.POST("/auth/logout", h.auth.Logout)
	authed.POST("/auth/change-password", middleware.PerIP(10*time.Second, 5), h.auth.ChangePassword)
	authed.GET("/users/me", h.user.Me)

	authed.GET("/accounts", h.account.List)
	authed.GET("/accounts/:accountId", h.account.Get)
	authed.GET("/accounts/:accountId/statements", h.statement.ListForAccount)

	// Statement creation is also capped per customer per hour in the service.
	authed.POST("/statements", middleware.PerIP(2*time.Second, 10), h.statement.Request)
	authed.GET("/statements", h.statement.List)
	// Status polling: generous, but bounded as a safety net.
	authed.GET("/statements/:id", middleware.PerIP(200*time.Millisecond, 30), h.statement.Get)
	authed.DELETE("/statements/:id", h.statement.Delete)
	authed.POST("/statements/:id/download-link", middleware.PerIP(2*time.Second, 10), h.statement.DownloadLink)
	authed.GET("/statements/:id/downloads", h.statement.Downloads)

}
