package nobitex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Errors to use with errors.Is.
var (
	// ErrNoCredentials is returned before any request is sent when a private
	// method is called on a client without credentials.
	ErrNoCredentials = errors.New("no credentials")

	// ErrUnauthorized matches HTTP 401: the credentials are wrong or expired,
	// or the API key lacks the permission.
	ErrUnauthorized = errors.New("unauthorized")

	// ErrRateLimited matches HTTP 429. See APIError.RetryAfter.
	ErrRateLimited = errors.New("rate limited")

	// ErrNotFound matches HTTP 404 and the code OrderNotFound.
	ErrNotFound = errors.New("not found")

	errTooLarge = fmt.Errorf("the response is larger than %d bytes", maxResponseBytes)
)

const (
	maxErrorBody  = 4 << 10
	maxDecodeBody = 64 << 10
)

// APIError is a failure reported by Nobitex. Some endpoints report failures
// with HTTP status 200 and "status": "failed" in the body.
type APIError struct {
	StatusCode int

	// Code is the error code of Nobitex, such as "InvalidSymbol". It can be
	// empty.
	Code string

	// Message is the message of Nobitex, or the text of the HTTP status.
	Message string

	// RetryAfter is how long Nobitex asks to wait before the next request to
	// the same endpoint. It is zero if Nobitex did not say.
	RetryAfter time.Duration

	// Body is the start of the response, at most 4 KiB.
	Body []byte
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("HTTP %d: %s: %s", e.StatusCode, e.Code, e.Message)
}

// Is reports whether e matches ErrUnauthorized, ErrRateLimited or ErrNotFound.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.StatusCode == http.StatusUnauthorized
	case ErrRateLimited:
		return e.StatusCode == http.StatusTooManyRequests || e.Code == "TooManyRequests"
	case ErrNotFound:
		return e.StatusCode == http.StatusNotFound || e.Code == "OrderNotFound"
	}
	return false
}

// DecodeError means that Nobitex answered with success, but the response could
// not be read. After PlaceOrder or a cancel, the change was probably made: look
// it up before sending the request again.
type DecodeError struct {
	// Body is the start of the response, at most 64 KiB. It is empty if
	// the response can hold a secret.
	Body []byte
	Err  error

	write bool
}

func (e *DecodeError) Error() string {
	if e.write {
		return fmt.Sprintf("the request was accepted and may have taken effect, but the response cannot be read: %v", e.Err)
	}
	return fmt.Sprintf("the response cannot be read: %v", e.Err)
}

func (e *DecodeError) Unwrap() error { return e.Err }

func newDecodeError(r request, body []byte, err error) *DecodeError {
	e := &DecodeError{Err: err, write: !r.retry && !r.sensitive}
	if r.sensitive {
		e.Err = errors.New("unexpected format") // the cause can quote the response
		return e
	}
	e.Body = bytes.Clone(body[:min(len(body), maxDecodeBody)])
	return e
}

// isFailure reports whether a body sent with a 2xx status has a top-level
// "status" that is not a success.
func isFailure(body []byte) bool {
	if bytes.HasPrefix(body, []byte(`{"status":"ok"`)) {
		return false // the usual case, without decoding the body twice
	}
	var envelope struct {
		Status any `json:"status"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	status, isText := envelope.Status.(string)
	return isText && status != "ok" && status != "success"
}

// newAPIError reads the known error formats from any body, JSON or not.
func newAPIError(resp *http.Response, body []byte) *APIError {
	e := &APIError{
		StatusCode: resp.StatusCode,
		Body:       bytes.Clone(body[:min(len(body), maxErrorBody)]),
	}
	var fields map[string]any
	_ = json.Unmarshal(body, &fields) // other bodies have no fields
	text := func(key string) string {
		v := fields[key]
		if list, ok := v.([]any); ok && len(list) > 0 {
			v = list[0]
		}
		switch v := v.(type) {
		case string:
			return v
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
		return ""
	}

	e.Code = text("code")
	// non_field_errors is used by /auth/login/.
	for _, key := range []string{"message", "detail", "non_field_errors"} {
		if e.Message == "" {
			e.Message = text(key)
		}
	}
	if status := text("updatedStatus"); e.Message == "" && status != "" {
		e.Message = "order status is " + status
	}
	if e.Message == "" && resp.StatusCode/100 != 2 {
		e.Message = http.StatusText(resp.StatusCode)
	}
	if e.Message == "" {
		e.Message = "unknown error"
	}

	now := time.Now()
	e.RetryAfter = max(parseRetryAfter(text("backOff"), now), parseRetryAfter(resp.Header.Get("Retry-After"), now))
	return e
}

// parseRetryAfter reads seconds or an HTTP date. It returns 0 for anything else.
func parseRetryAfter(s string, now time.Time) time.Duration {
	const limit = 24 * time.Hour
	s = strings.TrimSpace(s)
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		if n > 0 {
			return time.Duration(min(n, limit.Seconds()) * float64(time.Second))
		}
		return 0
	}
	if at, err := http.ParseTime(s); err == nil {
		return min(max(at.Sub(now), 0), limit)
	}
	return 0
}
