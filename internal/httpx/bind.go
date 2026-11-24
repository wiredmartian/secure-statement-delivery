package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
)

// maxJSONBodyBytes caps request bodies decoded by BindJSON.
const maxJSONBodyBytes = 64 << 10

func init() {
	// Report validation errors using JSON field names (full_name, not FullName).
	if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
		v.RegisterTagNameFunc(func(f reflect.StructField) string {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "-" {
				return ""
			}
			return name
		})
	}
}

// BindJSON decodes the body into dst strictly (JSON content type, size cap,
// no unknown fields, a single object) and then runs `binding` tag validation.
// On failure it writes the error response and returns false.
func BindJSON(c *gin.Context, dst any) bool {
	if c.ContentType() != binding.MIMEJSON {
		Error(c, http.StatusUnsupportedMediaType, CodeUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}

	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxJSONBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeDecodeError(c, err)
		return false
	}
	if dec.More() {
		Error(c, http.StatusBadRequest, CodeInvalidJSON, "request body must contain a single JSON object")
		return false
	}

	if err := binding.Validator.ValidateStruct(dst); err != nil {
		var verrs validator.ValidationErrors
		if !errors.As(err, &verrs) {
			InternalError(c, fmt.Errorf("validate request: %w", err))
			return false
		}
		details := make([]FieldError, 0, len(verrs))
		for _, fe := range verrs {
			details = append(details, FieldError{Field: fe.Field(), Message: describe(fe)})
		}
		ValidationError(c, details)
		return false
	}
	return true
}

var quotedName = regexp.MustCompile(`"([^"]+)"`)

func writeDecodeError(c *gin.Context, err error) {
	var maxErr *http.MaxBytesError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.As(err, &maxErr):
		Error(c, http.StatusRequestEntityTooLarge, CodeBodyTooLarge,
			fmt.Sprintf("request body must not exceed %d bytes", maxJSONBodyBytes))
	case errors.Is(err, io.EOF):
		Error(c, http.StatusBadRequest, CodeInvalidJSON, "request body must not be empty")
	case errors.As(err, &typeErr) && typeErr.Field != "":
		Error(c, http.StatusBadRequest, CodeInvalidJSON, fmt.Sprintf("field %q has the wrong type", typeErr.Field))
	case strings.Contains(err.Error(), "unknown field"):
		msg := "request body contains an unknown field"
		if m := quotedName.FindStringSubmatch(err.Error()); m != nil {
			msg = fmt.Sprintf("unknown field %q", m[1])
		}
		Error(c, http.StatusBadRequest, CodeInvalidJSON, msg)
	default:
		Error(c, http.StatusBadRequest, CodeInvalidJSON, "request body is not valid JSON")
	}
}

func describe(fe validator.FieldError) string {
	switch fe.Tag() {
	case "required":
		return "is required"
	case "email":
		return "must be a valid email address"
	case "max":
		return "must be at most " + fe.Param() + unit(fe)
	case "min":
		return "must be at least " + fe.Param() + unit(fe)
	case "uuid":
		return "must be a UUID"
	case "datetime":
		return "must be a date in YYYY-MM-DD format"
	default:
		return "is invalid"
	}
}

// unit names what min and max count: characters for strings, nothing for numbers.
func unit(fe validator.FieldError) string {
	if fe.Kind() == reflect.String {
		return " characters"
	}
	return ""
}
