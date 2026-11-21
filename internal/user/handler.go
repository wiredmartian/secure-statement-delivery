package user

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/wiredmartian/secure-statement-delivery/internal/auth"
	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
)

type Handler struct{ repo *Repository }

func NewHandler(repo *Repository) *Handler { return &Handler{repo: repo} }

// Me handles GET /users/me.
func (h *Handler) Me(c *gin.Context) {
	p := auth.MustPrincipal(c)
	profile, err := h.repo.Profile(c.Request.Context(), p.UserID)
	if errors.Is(err, ErrNotFound) {
		httpx.Error(c, http.StatusUnauthorized, httpx.CodeUnauthorized, "account no longer exists")
		return
	}
	if err != nil {
		httpx.InternalError(c, err)
		return
	}
	profile.CreatedAt = profile.CreatedAt.UTC()
	c.JSON(http.StatusOK, profile)
}
