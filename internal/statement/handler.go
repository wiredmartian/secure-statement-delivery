package statement

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/wiredmartian/secure-statement-delivery/internal/auth"
	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
)

const (
	codeAccountNotFound      = "account_not_found"
	codeStatementNotFound    = "statement_not_found"
	codeStatementNotReady    = "statement_not_ready"
	codeStatementGone        = "statement_gone"
	codeIdempotencyKeyReused = "idempotency_key_reused"
	codeRateLimited          = "statement_rate_limited"

	defaultLinkTTL = 300 * time.Second
	maxLinkTTL     = 900 * time.Second

	// Suggested poll interval while a statement is generating.
	pollAfterSeconds = "2"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

type statementResponse struct {
	ID           uuid.UUID  `json:"id"`
	AccountID    uuid.UUID  `json:"account_id"`
	StartDate    httpx.Date `json:"start_date"`
	EndDate      httpx.Date `json:"end_date"`
	Status       string     `json:"status"`
	FileSize     *int64     `json:"file_size,omitempty"`
	ErrorMessage *string    `json:"error_message,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	StatusURL    string     `json:"status_url"`
}

func statusURL(id uuid.UUID) string { return "/api/v1/statements/" + id.String() }

func toResponse(s Statement) statementResponse {
	r := statementResponse{
		ID:        s.ID,
		AccountID: s.AccountID,
		StartDate: httpx.Date{Time: s.StartDate},
		EndDate:   httpx.Date{Time: s.EndDate},
		Status:    s.Status,
		CreatedAt: s.CreatedAt.UTC(),
		StatusURL: statusURL(s.ID),
	}
	if s.Status == StatusReady {
		r.FileSize = s.FileSize
	}
	if s.Status == StatusFailed {
		r.ErrorMessage = s.ErrorMessage
	}
	if s.CompletedAt != nil {
		t := s.CompletedAt.UTC()
		r.CompletedAt = &t
	}
	if s.ExpiresAt != nil && (s.Status == StatusReady || s.Status == StatusExpired) {
		t := s.ExpiresAt.UTC()
		r.ExpiresAt = &t
	}
	return r
}

type requestBody struct {
	AccountID string `json:"account_id" binding:"required,uuid"`
	StartDate string `json:"start_date" binding:"required,datetime=2006-01-02"`
	EndDate   string `json:"end_date" binding:"required,datetime=2006-01-02"`
}

// Request handles POST /statements. It answers 202 while the statement is
// being generated and 200 when an existing ready statement is returned.
func (h *Handler) Request(c *gin.Context) {
	var body requestBody
	if !httpx.BindJSON(c, &body) {
		return
	}
	key := c.GetHeader("Idempotency-Key")
	if !validIdempotencyKey(key) {
		httpx.ValidationError(c, []httpx.FieldError{{Field: "Idempotency-Key", Message: "must be 1 to 255 printable ASCII characters"}})
		return
	}
	in := RequestInput{
		AccountID:      uuid.MustParse(body.AccountID),
		StartDate:      mustParseDate(body.StartDate),
		EndDate:        mustParseDate(body.EndDate),
		IdempotencyKey: key,
	}

	st, err := h.svc.Request(c.Request.Context(), auth.MustPrincipal(c).UserID, in)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.Header("Location", statusURL(st.ID))
	status := http.StatusOK
	if st.InFlight() {
		status = http.StatusAccepted
		c.Header("Retry-After", pollAfterSeconds)
	}
	c.JSON(status, toResponse(st))
}

// Get handles GET /statements/:id.
func (h *Handler) Get(c *gin.Context) {
	id, ok := statementID(c)
	if !ok {
		return
	}
	st, err := h.svc.Get(c.Request.Context(), auth.MustPrincipal(c).UserID, id)
	if err != nil {
		h.fail(c, err)
		return
	}
	if st.InFlight() {
		c.Header("Retry-After", pollAfterSeconds)
	}
	c.JSON(http.StatusOK, toResponse(st))
}

type downloadLinkBody struct {
	ExpiresInSeconds int `json:"expires_in_seconds" binding:"omitempty,min=1"`
}

// DownloadLink handles POST /statements/:id/download-link. The body is
// optional; the requested expiry is capped at 15 minutes.
func (h *Handler) DownloadLink(c *gin.Context) {
	id, ok := statementID(c)
	if !ok {
		return
	}
	ttl := defaultLinkTTL
	if c.Request.ContentLength != 0 {
		var body downloadLinkBody
		if !httpx.BindJSON(c, &body) {
			return
		}
		if body.ExpiresInSeconds > 0 {
			ttl = min(time.Duration(body.ExpiresInSeconds)*time.Second, maxLinkTTL)
		}
	}

	link, err := h.svc.IssueDownloadLink(c.Request.Context(), auth.MustPrincipal(c).UserID, id, ttl, requestMeta(c))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"url":                link.URL,
		"expires_at":         link.ExpiresAt,
		"expires_in_seconds": int(math.Round(time.Until(link.ExpiresAt).Seconds())),
	})
}

// Downloads handles GET /statements/:id/downloads.
func (h *Handler) Downloads(c *gin.Context) {
	id, ok := statementID(c)
	if !ok {
		return
	}
	items, err := h.svc.Downloads(c.Request.Context(), auth.MustPrincipal(c).UserID, id)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h *Handler) fail(c *gin.Context, err error) {
	var ve *ValidationError
	var gone *GoneError
	var rl *RateLimitError
	switch {
	case errors.As(err, &ve):
		httpx.ValidationError(c, []httpx.FieldError{{Field: ve.Field, Message: ve.Message}})
	case errors.Is(err, ErrNotFound):
		httpx.Error(c, http.StatusNotFound, codeStatementNotFound, "statement not found")
	case errors.Is(err, ErrAccountNotFound):
		httpx.Error(c, http.StatusNotFound, codeAccountNotFound, "account not found")
	case errors.Is(err, ErrNotReady):
		httpx.Error(c, http.StatusConflict, codeStatementNotReady, "statement is not ready for download")
	case errors.As(err, &gone):
		httpx.Error(c, http.StatusGone, codeStatementGone, gone.Reason)
	case errors.Is(err, ErrIdempotencyKeyReused):
		httpx.Error(c, http.StatusConflict, codeIdempotencyKeyReused, "Idempotency-Key was already used for a different request")
	case errors.As(err, &rl):
		c.Header("Retry-After", strconv.Itoa(int(math.Ceil(rl.RetryAfter.Seconds()))))
		httpx.Error(c, http.StatusTooManyRequests, codeRateLimited, "too many statement requests, try again later")
	default:
		httpx.InternalError(c, err)
	}
}

// statementID parses :id. A malformed ID is reported as not found, like any
// other ID the caller cannot see.
func statementID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Error(c, http.StatusNotFound, codeStatementNotFound, "statement not found")
		return uuid.Nil, false
	}
	return id, true
}

// mustParseDate parses a date the binding tag has already validated, so an
// error here is a programming bug.
func mustParseDate(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(fmt.Sprintf("statement: date %q passed validation but does not parse: %v", s, err))
	}
	return t
}

func validIdempotencyKey(k string) bool {
	if len(k) > 255 {
		return false
	}
	for _, b := range []byte(k) {
		if b < 0x21 || b > 0x7e { // printable ASCII, no spaces
			return false
		}
	}
	return true
}

func requestMeta(c *gin.Context) RequestMeta {
	return RequestMeta{IP: c.ClientIP(), UserAgent: c.Request.UserAgent()}
}
