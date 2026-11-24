package account

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/wiredmartian/secure-statement-delivery/internal/auth"
	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
)

type Handler struct{ repo *Repository }

func NewHandler(repo *Repository) *Handler { return &Handler{repo: repo} }

// List handles GET /accounts.
func (h *Handler) List(c *gin.Context) {
	accounts, err := h.repo.List(c.Request.Context(), auth.MustPrincipal(c).UserID)
	if err != nil {
		httpx.InternalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": accounts})
}

// Get handles GET /accounts/:accountId.
func (h *Handler) Get(c *gin.Context) {
	id, err := uuid.Parse(c.Param("accountId"))
	if err != nil {
		notFound(c)
		return
	}
	a, err := h.repo.Get(c.Request.Context(), auth.MustPrincipal(c).UserID, id)
	if errors.Is(err, ErrNotFound) {
		notFound(c)
		return
	}
	if err != nil {
		httpx.InternalError(c, err)
		return
	}
	c.JSON(http.StatusOK, a)
}

// notFound writes the single response used for missing and foreign accounts.
func notFound(c *gin.Context) {
	httpx.Error(c, http.StatusNotFound, httpx.CodeNotFound, "account not found")
}
