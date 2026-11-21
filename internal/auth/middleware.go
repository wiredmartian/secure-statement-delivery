package auth

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
)

const principalKey = "auth.principal"

// RequireAuth rejects requests without a valid "Authorization: Bearer <token>".
func RequireAuth(tokens *TokenIssuer) gin.HandlerFunc {
	return func(c *gin.Context) {
		scheme, raw, ok := strings.Cut(c.GetHeader("Authorization"), " ")
		raw = strings.TrimSpace(raw)
		if !ok || !strings.EqualFold(scheme, "Bearer") || raw == "" {
			c.Header("WWW-Authenticate", `Bearer`)
			httpx.Error(c, http.StatusUnauthorized, httpx.CodeUnauthorized, "missing or invalid access token")
			return
		}
		p, err := tokens.Parse(raw)
		if err != nil {
			c.Header("WWW-Authenticate", `Bearer error="invalid_token"`)
			httpx.Error(c, http.StatusUnauthorized, httpx.CodeUnauthorized, "missing or invalid access token")
			return
		}
		c.Set(principalKey, p)
		c.Next()
	}
}

// MustPrincipal returns the caller set by RequireAuth. It panics if called on
// a route without RequireAuth, which is a wiring bug.
func MustPrincipal(c *gin.Context) Principal {
	p, ok := c.Get(principalKey)
	if !ok {
		panic("auth.MustPrincipal called on a route without RequireAuth")
	}
	return p.(Principal)
}
