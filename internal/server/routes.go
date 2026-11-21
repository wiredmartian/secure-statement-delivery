package server

import (
	"github.com/gin-gonic/gin"

	"github.com/wiredmartian/secure-statement-delivery/internal/health"
)

func registerRoutes(r *gin.Engine) {
	r.GET("/health", health.Liveness)
	// r.GET("/health/ready", ...)

	_ = r.Group("/api/v1")
	// Public:  POST /auth/register, /auth/login, /auth/refresh
	// Authed:  /auth/logout, /auth/change-password, /users/me, /users/me/activity
	//          /accounts, /accounts/:accountId, /accounts/:accountId/statements
	//          /statements, /statements/:id, /statements/:id/download-link,
	//          /statements/:id/downloads
}
