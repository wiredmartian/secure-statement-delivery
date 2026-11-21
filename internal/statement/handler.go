package statement

import (
	"errors"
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

	defaultPageSize = 20
	maxPageSize     = 100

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

// List handles GET /statements.
func (h *Handler) List(c *gin.Context) {
	var accountID *uuid.UUID
	if v := c.Query("account_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.ValidationError(c, []httpx.FieldError{{Field: "account_id", Message: "must be a UUID"}})
			return
		}
		accountID = &id
	}
	h.list(c, accountID)
}

// ListForAccount handles GET /accounts/:accountId/statements.
func (h *Handler) ListForAccount(c *gin.Context) {
	id, err := uuid.Parse(c.Param("accountId"))
	if err != nil {
		httpx.Error(c, http.StatusNotFound, codeAccountNotFound, "account not found")
		return
	}
	h.list(c, &id)
}

func (h *Handler) list(c *gin.Context, accountID *uuid.UUID) {
	in := ListInput{AccountID: accountID, PageSize: defaultPageSize}
	var problems []httpx.FieldError

	if v := c.Query("status"); v != "" {
		switch v {
		case StatusPending, StatusProcessing, StatusReady, StatusFailed, StatusExpired:
			in.Status = v
		default:
			problems = append(problems, httpx.FieldError{Field: "status", Message: "must be one of: pending processing ready failed expired"})
		}
	}
	if v := c.Query("page_size"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPageSize {
			problems = append(problems, httpx.FieldError{Field: "page_size", Message: "must be between 1 and 100"})
		} else {
			in.PageSize = n
		}
	}
	if v := c.Query("cursor"); v != "" {
		cur, err := httpx.DecodeCursor(v)
		if err != nil {
			problems = append(problems, httpx.FieldError{Field: "cursor", Message: "is invalid"})
		} else {
			in.Cursor = &cur
		}
	}
	if len(problems) > 0 {
		httpx.ValidationError(c, problems)
		return
	}

	items, next, err := h.svc.List(c.Request.Context(), auth.MustPrincipal(c).UserID, in)
	if err != nil {
		h.fail(c, err)
		return
	}
	out := make([]statementResponse, len(items))
	for i, s := range items {
		out[i] = toResponse(s)
	}
	var nextCursor *string
	if next != "" {
		nextCursor = &next
	}
	c.JSON(http.StatusOK, gin.H{"items": out, "next_cursor": nextCursor})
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

// Delete handles DELETE /statements/:id.
func (h *Handler) Delete(c *gin.Context) {
	id, ok := statementID(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), auth.MustPrincipal(c).UserID, id, requestMeta(c)); err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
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

// mustParseDate parses a date the binding tag has already validated.
func mustParseDate(s string) time.Time {
	t, _ := time.Parse(time.DateOnly, s)
	return t
}

func validIdempotencyKey(k string) bool {
	if len(k) > 255 {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x21 || k[i] > 0x7e {
			return false
		}
	}
	return true
}

func requestMeta(c *gin.Context) RequestMeta {
	return RequestMeta{IP: c.ClientIP(), UserAgent: c.Request.UserAgent()}
}
