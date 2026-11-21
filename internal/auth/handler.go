package auth

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
)

// Error codes specific to authentication.
const (
	codeEmailTaken             = "email_taken"
	codeInvalidCredentials     = "invalid_credentials"
	codeTooManyAttempts        = "too_many_attempts"
	codeInvalidRefreshToken    = "invalid_refresh_token"
	codeInvalidCurrentPassword = "invalid_current_password"
	codeWeakPassword           = "weak_password"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

type registerRequest struct {
	Email    string `json:"email" binding:"required,email,max=254"`
	Password string `json:"password" binding:"required"` // length and strength checked by the policy
	FullName string `json:"full_name" binding:"required,max=200"`
}

type registerResponse struct {
	ID uuid.UUID `json:"id"`
}

type loginRequest struct {
	Email    string `json:"email" binding:"required,max=254"`
	Password string `json:"password" binding:"required,max=1024"`
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token" binding:"required,max=256"`
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password" binding:"required,max=1024"`
	NewPassword     string `json:"new_password" binding:"required"`
}

type tokenResponse struct {
	AccessToken           string    `json:"access_token"`
	TokenType             string    `json:"token_type"`
	ExpiresIn             int       `json:"expires_in"`
	AccessTokenExpiresAt  time.Time `json:"access_token_expires_at"`
	RefreshToken          string    `json:"refresh_token"`
	RefreshTokenExpiresAt time.Time `json:"refresh_token_expires_at"`
}

func newTokenResponse(p TokenPair) tokenResponse {
	return tokenResponse{
		AccessToken:           p.AccessToken,
		TokenType:             "Bearer",
		ExpiresIn:             int(math.Round(time.Until(p.AccessTokenExpiresAt).Seconds())),
		AccessTokenExpiresAt:  p.AccessTokenExpiresAt.UTC(),
		RefreshToken:          p.RefreshToken,
		RefreshTokenExpiresAt: p.RefreshTokenExpiresAt.UTC(),
	}
}

// Register handles POST /auth/register.
func (h *Handler) Register(c *gin.Context) {
	var req registerRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	req.FullName = strings.TrimSpace(req.FullName)
	if req.FullName == "" {
		httpx.ValidationError(c, []httpx.FieldError{{Field: "full_name", Message: "is required"}})
		return
	}
	id, err := h.svc.Register(c.Request.Context(), req.Email, req.Password, req.FullName)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, registerResponse{ID: id})
}

// Login handles POST /auth/login.
func (h *Handler) Login(c *gin.Context) {
	var req loginRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	pair, err := h.svc.Login(c.Request.Context(), req.Email, req.Password, requestMeta(c))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, newTokenResponse(pair))
}

// Refresh handles POST /auth/refresh.
func (h *Handler) Refresh(c *gin.Context) {
	var req refreshRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	pair, err := h.svc.Refresh(c.Request.Context(), req.RefreshToken, requestMeta(c))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, newTokenResponse(pair))
}

// Logout handles POST /auth/logout. It ends the session the access token
// belongs to, so no body is needed.
func (h *Handler) Logout(c *gin.Context) {
	if err := h.svc.Logout(c.Request.Context(), MustPrincipal(c), requestMeta(c)); err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// ChangePassword handles POST /auth/change-password.
func (h *Handler) ChangePassword(c *gin.Context) {
	var req changePasswordRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	err := h.svc.ChangePassword(c.Request.Context(), MustPrincipal(c), req.CurrentPassword, req.NewPassword, requestMeta(c))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *Handler) fail(c *gin.Context, err error) {
	var policy *PasswordPolicyError
	var locked *LockedError
	switch {
	case errors.As(err, &policy):
		httpx.Error(c, http.StatusBadRequest, codeWeakPassword, policy.Reason)
	case errors.Is(err, ErrEmailTaken):
		httpx.Error(c, http.StatusConflict, codeEmailTaken, "an account with this email already exists")
	case errors.Is(err, ErrInvalidCredentials):
		httpx.Error(c, http.StatusUnauthorized, codeInvalidCredentials, "invalid email or password")
	case errors.As(err, &locked):
		secs := max(1, int(math.Ceil(time.Until(locked.Until).Seconds())))
		c.Header("Retry-After", strconv.Itoa(secs))
		httpx.Error(c, http.StatusTooManyRequests, codeTooManyAttempts, "too many failed login attempts, try again later")
	case errors.Is(err, ErrInvalidRefreshToken):
		httpx.Error(c, http.StatusUnauthorized, codeInvalidRefreshToken, "refresh token is invalid or expired")
	case errors.Is(err, ErrInvalidCurrentPassword):
		httpx.Error(c, http.StatusBadRequest, codeInvalidCurrentPassword, "current password is incorrect")
	default:
		httpx.InternalError(c, err)
	}
}

func requestMeta(c *gin.Context) RequestMeta {
	return RequestMeta{IP: c.ClientIP(), UserAgent: c.Request.UserAgent()}
}
