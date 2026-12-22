package nobitex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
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
	// or the API key lacks the permission. It also matches a login that Nobitex
	// rejected with HTTP 403.
	ErrUnauthorized = errors.New("unauthorized")

	// ErrRateLimited matches HTTP 429. See APIError.RetryAfter.
	ErrRateLimited = errors.New("rate limited")

	// ErrNotFound matches HTTP 404 and the code OrderNotFound.
	ErrNotFound = errors.New("not found")

	// ErrOutcomeUnknown matches an error of a method that places, changes or
	// cancels orders, if it does not tell whether Nobitex did it: after a network
	// error or timeout, HTTP 3xx, 408 and 5xx, and a response that is unreadable,
	// incomplete or contradicts its HTTP status. CancelOrders may also have done a part of its work. Look at
	// your orders before you do anything else, see PlaceOrder and CancelOrders.
	ErrOutcomeUnknown = errors.New("outcome unknown")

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

	// Body is the start of the response, at most 4 KiB. It is empty if the
	// response can hold a secret.
	Body []byte

	unknown bool // matches ErrOutcomeUnknown
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("HTTP %d: %s: %s", e.StatusCode, e.Code, e.Message)
}

// Is matches ErrUnauthorized, ErrRateLimited, ErrNotFound and ErrOutcomeUnknown.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.StatusCode == http.StatusUnauthorized
	case ErrRateLimited:
		return e.StatusCode == http.StatusTooManyRequests || e.Code == "TooManyRequests"
	case ErrNotFound:
		return e.StatusCode == http.StatusNotFound || e.Code == "OrderNotFound"
	case ErrOutcomeUnknown:
		return e.unknown
	}
	return false
}

// DecodeError means that Nobitex answered, but the response is incomplete, cannot
// be read or contradicts itself, such as a refusal that contains the placed order.
// In the last case Err is an *APIError. It matches ErrOutcomeUnknown after a request
// that changes something.
type DecodeError struct {
	// OrderID is the id of the order in the response to a request that changes
	// something, or 0 if it has none. After PlaceOCO it is the id of the first
	// order, and after ReplaceOrder that of the new one.
	OrderID int64

	// Body is the start of the response, at most 64 KiB. It is empty if
	// the response can hold a secret.
	Body []byte
	Err  error

	write    bool
	accepted bool // the status "ok" was read
}

func (e *DecodeError) Error() string {
	var text string
	switch {
	case e.accepted:
		text = "the request was accepted, but "
	case e.write:
		text = "the request may have taken effect, but "
	}
	if _, ok := e.Err.(*APIError); ok {
		text += "the response contradicts itself"
	} else {
		text += "the response cannot be read"
	}
	if e.OrderID != 0 {
		text += fmt.Sprintf(" (order %d)", e.OrderID)
	}
	return fmt.Sprintf("%s: %v", text, e.Err)
}

func (e *DecodeError) Unwrap() error { return e.Err }

// Is matches ErrOutcomeUnknown.
func (e *DecodeError) Is(target error) bool { return target == ErrOutcomeUnknown && e.write }

func newDecodeError(r request, body []byte, err error) *DecodeError {
	e := &DecodeError{Err: err, write: r.changes()}
	if e.write {
		e.accepted = saysOK(body)
		if m := orderID.FindSubmatch(body); m != nil {
			e.OrderID, _ = strconv.ParseInt(string(m[1]), 10, 64)
		}
	}
	if !r.sensitive {
		e.Body = bytes.Clone(body[:min(len(body), maxDecodeBody)])
	}
	return e
}

// These also work for a body that breaks off. The id must be followed by another
// character, because its last digits could be missing.
var (
	startsOK = regexp.MustCompile(`^\s*\{\s*"status"\s*:\s*"ok"`)
	anyOrder = regexp.MustCompile(`"orders?"\s*:\s*\[?\s*\{`)
	orderID  = regexp.MustCompile(`"orders?"\s*:\s*\[?\s*\{[^{}]*?"id"\s*:\s*([0-9]+)[\s,}]`)
)

// lostError is a network error after which a request may have taken effect.
type lostError struct{ error }

func (e lostError) Error() string        { return e.error.Error() + " (the request may have taken effect)" }
func (e lostError) Unwrap() error        { return e.error }
func (e lostError) Is(target error) bool { return target == ErrOutcomeUnknown }

// readStatus returns the top-level "status" of a body, or nil.
func readStatus(body []byte) any {
	if bytes.HasPrefix(body, []byte(`{"status":"ok"`)) {
		return "ok" // the usual case, without decoding the body twice
	}
	var envelope struct {
		Status any `json:"status"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return nil
	}
	return envelope.Status
}

// contradicts reports whether a failure says that it is a success, or has an order
// that should not exist.
func (r request) contradicts(body []byte) bool {
	return saysOK(body) || anyOrder.Match(body) && !r.failsWithOrder
}

// saysOK also reads a body that breaks off.
func saysOK(body []byte) bool { return startsOK.Match(body) || isOK(readStatus(body)) }

func isOK(status any) bool { return status == "ok" || status == "success" }

// isFailure reports whether a body sent with a 2xx status has a text as its
// status that is not a success.
func isFailure(body []byte) bool {
	status := readStatus(body)
	_, isText := status.(string)
	return isText && !isOK(status)
}

// failure returns the error for a response that reports one.
func failure(r request, resp *http.Response, body []byte) error {
	err := newAPIError(r, resp, body)
	if r.contradicts(body) {
		return newDecodeError(r, body, err)
	}
	return err
}

// newAPIError reads the known error formats from any body, JSON or not.
func newAPIError(r request, resp *http.Response, body []byte) *APIError {
	e := &APIError{StatusCode: resp.StatusCode}
	if !r.sensitive {
		e.Body = errorBody(body)
	}
	var fields map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	_ = decoder.Decode(&fields) // other bodies have no fields
	text := func(key string) string {
		v := fields[key]
		if list, ok := v.([]any); ok && len(list) > 0 {
			v = list[0]
		}
		switch v := v.(type) {
		case string:
			return v
		case json.Number:
			return v.String()
		}
		return ""
	}

	e.Code = text("code")
	if r.changes() {
		refused := resp.StatusCode/100 == 4 && resp.StatusCode != http.StatusRequestTimeout ||
			resp.StatusCode/100 == 2 && readStatus(body) == "failed"
		e.unknown = !refused || r.bulk && !e.beforeAnyWork()
	}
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

// beforeAnyWork reports whether a refusal is about the request as a whole:
// credentials, rate limit, parameters or permissions.
func (e *APIError) beforeAnyWork() bool {
	switch e.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return true
	}
	switch e.Code {
	case "TooManyRequests", "ParseError", "InvalidMarketPair", "TradingUnavailable", "FeatureUnavailable":
		return true
	}
	return false
}

func errorBody(body []byte) []byte { return bytes.Clone(body[:min(len(body), maxErrorBody)]) }

// parseRetryAfter reads seconds or an HTTP date. It returns 0 for anything else.
func parseRetryAfter(s string, now time.Time) time.Duration {
	const limit = 24 * time.Hour
	s = strings.TrimSpace(s)
	// A number that is out of range is read as infinite.
	if n, err := strconv.ParseFloat(s, 64); err == nil || errors.Is(err, strconv.ErrRange) {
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
