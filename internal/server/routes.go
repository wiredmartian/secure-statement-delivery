package server

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/wiredmartian/secure-statement-delivery/internal/auth"
	"github.com/wiredmartian/secure-statement-delivery/internal/health"
	"github.com/wiredmartian/secure-statement-delivery/internal/middleware"
)

func registerRoutes(r *gin.Engine, d Deps, h handlers) {
	r.GET("/health", health.Liveness)
	r.GET("/health/ready", health.Readiness(d.DB))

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

	// Still to come:
	//   GET  /users/me/activity
	//   GET  /accounts, /accounts/:accountId, /accounts/:accountId/statements
	//   POST /statements, GET /statements, GET /statements/:id, DELETE /statements/:id
	//   POST /statements/:id/download-link, GET /statements/:id/downloads
}
