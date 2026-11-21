package httpx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type sample struct {
	Email    string `json:"email" binding:"required,email"`
	FullName string `json:"full_name" binding:"required,max=5"`
}

func bind(t *testing.T, contentType, body string) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", contentType)
	var s sample
	return w, BindJSON(c, &s)
}

func TestBindJSON(t *testing.T) {
	tests := []struct {
		name, ctype, body string
		ok                bool
		status            int
		code, contains    string
	}{
		{"valid", "application/json", `{"email":"a@b.co","full_name":"Jo"}`, true, 200, "", ""},
		{"charset ok", "application/json; charset=utf-8", `{"email":"a@b.co","full_name":"Jo"}`, true, 200, "", ""},
		{"wrong content type", "text/plain", `{}`, false, 415, CodeUnsupportedMediaType, ""},
		{"empty", "application/json", ``, false, 400, CodeInvalidJSON, "empty"},
		{"malformed", "application/json", `{"email":`, false, 400, CodeInvalidJSON, "not valid JSON"},
		{"unknown field", "application/json", `{"email":"a@b.co","full_name":"Jo","admin":true}`, false, 400, CodeInvalidJSON, `unknown field \"admin\"`},
		{"trailing data", "application/json", `{"email":"a@b.co","full_name":"Jo"} {}`, false, 400, CodeInvalidJSON, "single"},
		{"wrong type", "application/json", `{"email":5,"full_name":"Jo"}`, false, 400, CodeInvalidJSON, "email"},
		{"validation", "application/json", `{"email":"nope","full_name":"Toolong"}`, false, 400, CodeValidation, "full_name"},
		{"too large", "application/json", `{"email":"` + strings.Repeat("a", MaxJSONBodyBytes) + `"}`, false, 413, CodeBodyTooLarge, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, ok := bind(t, tt.ctype, tt.body)
			if ok != tt.ok {
				t.Fatalf("ok=%v want %v (body %s)", ok, tt.ok, w.Body.String())
			}
			if tt.ok {
				return
			}
			if w.Code != tt.status {
				t.Fatalf("status=%d want %d", w.Code, tt.status)
			}
			var resp ErrorResponse
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Code != tt.code {
				t.Fatalf("code=%q want %q", resp.Code, tt.code)
			}
			if tt.contains != "" && !strings.Contains(w.Body.String(), tt.contains) {
				t.Fatalf("body %s does not contain %q", w.Body.String(), tt.contains)
			}
		})
	}
}
