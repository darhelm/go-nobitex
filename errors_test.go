package nobitex

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAPIErrorParsing(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		code    string
		message string
		is      error
	}{
		{"live: bad symbol", 400, fixture(t, "error_symbol.json"), "InvalidSymbol", `The symbol "NOPE" is not a valid market pair.`, nil},
		{"live: missing token", 401, fixture(t, "error_detail.json"), "", "اطلاعات برای اعتبارسنجی ارسال نشده است.", ErrUnauthorized},
		{"live: html page", 404, fixture(t, "error_not_found.html"), "", "Not Found", ErrNotFound},
		{"cdn page", 502, "<html><h1>Bad gateway</h1>", "", "Bad Gateway", nil},
		{"empty body", 403, "", "", "Forbidden", nil},
		{"rate limit", 429, `{"status":"failed","code":"TooManyRequests","message":"wait"}`, "TooManyRequests", "wait", ErrRateLimited},
		{"legacy login", 403, `{"code":"InvalidCredential","non_field_errors":["Unable to log in."]}`, "InvalidCredential", "Unable to log in.", nil},
		{"numeric code", 400, `{"code":17,"message":null}`, "17", "Bad Request", nil},
		{"unknown HTTP status", 599, `[]`, "", "unknown error", nil},
		{"order not found", 200, `{"status":"failed","code":"OrderNotFound","message":"Order not found"}`, "OrderNotFound", "Order not found", ErrNotFound},
		{"failure with status 200", 200, `{"status":"failed","code":"SmallOrder","message":"too small","clientOrderId":"a"}`, "SmallOrder", "too small", nil},
		{"failure with spaces", 200, "\n{ \"code\": \"X\", \"status\" : \"failed\" }", "X", "unknown error", nil},
		{"unknown envelope status", 200, `{"status":"error","message":"m"}`, "", "m", nil},
		{"cancel not applied", 200, `{"status":"failed","updatedStatus":"Done","order":{"id":5}}`, "", "order status is Done", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := replies(t, tt.status, tt.body)
			c := newTestClient(t, Options{BaseURL: srv.URL, MaxRetries: -1})
			_, err := c.do(t.Context(), readRequest)
			got := wantAPIError(t, err, tt.status, tt.code)
			if got.Message != tt.message {
				t.Errorf("Message = %q, want %q", got.Message, tt.message)
			}
			if string(got.Body) != tt.body {
				t.Errorf("Body = %q", got.Body)
			}
			if !strings.Contains(err.Error(), tt.message) || !strings.Contains(err.Error(), tt.code) {
				t.Errorf("Error() = %q", err)
			}
			for _, sentinel := range []error{ErrUnauthorized, ErrRateLimited, ErrNotFound, ErrNoCredentials} {
				if errors.Is(err, sentinel) != (sentinel == tt.is) {
					t.Errorf("errors.Is(err, %v) = %v", sentinel, errors.Is(err, sentinel))
				}
			}
		})
	}
}

func TestSuccessfulEnvelopes(t *testing.T) {
	for _, body := range []string{
		`{"status":"ok"}`, `{"status":"success"}`, `{"s":"no_data"}`, `{}`,
		`{"status":"ok","order":{"exitOrders":[{"status":"failed"}]}}`,
		`{"order":{"status":"failed"}}`,
	} {
		srv := replies(t, 200, body)
		if got, err := newTestClient(t, Options{BaseURL: srv.URL}).do(t.Context(), readRequest); err != nil || string(got) != body {
			t.Errorf("%s: got %s, %v", body, got, err)
		}
	}
}

func TestAPIErrorBodyIsCapped(t *testing.T) {
	srv := replies(t, 400, `{"message":"m","pad":"`+strings.Repeat("x", 10_000)+`"}`)
	_, err := newTestClient(t, Options{BaseURL: srv.URL}).do(t.Context(), readRequest)
	if got := wantAPIError(t, err, 400, ""); len(got.Body) != 4096 || got.Message != "m" {
		t.Errorf("%d bytes, message %q", len(got.Body), got.Message)
	}
}

func TestRetryAfterValues(t *testing.T) {
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	for value, want := range map[string]time.Duration{
		"7": 7 * time.Second, "0.5": 500 * time.Millisecond, "0": 0, "-3": 0, "soon": 0, "": 0, "NaN": 0, "1e300": 24 * time.Hour,
		"Tue, 22 Dec 2026 00:00:30 GMT": 30 * time.Second,
		"Mon, 21 Dec 2026 00:00:30 GMT": 0,
	} {
		if got := parseRetryAfter(value, now); got != want {
			t.Errorf("%q: got %v, want %v", value, got, want)
		}
	}
}

func TestErrorHidesSecrets(t *testing.T) {
	srv := replies(t, 200, "")
	srv.Close()
	r := writeRequest
	r.query = url.Values{"q": {"signed-query"}}
	for name, opts := range map[string]Options{
		"api key": {APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey},
		"token":   {Token: "secret-token"},
		"login":   {Username: "user@example.com", Password: "hunter2", TOTPSecret: rfcSecret},
	} {
		opts.BaseURL = srv.URL
		_, err := newTestClient(t, opts).do(t.Context(), r)
		if err == nil {
			t.Fatalf("%s: want a dial error", name)
		}
		for _, secret := range []string{docsPublicKey, docsPrivateKey, "secret-token", "hunter2", rfcSecret, "user@example.com", "signed-query", "Signature"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: %q contains %q", name, err, secret)
			}
		}
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			t.Errorf("%s: the chain has a *url.Error, which holds the full URL", name)
		}
	}
}

func TestTimeoutIsDeadlineExceeded(t *testing.T) {
	release := make(chan struct{})
	srv := newRecorder(t, func(http.ResponseWriter, *http.Request, int) { <-release })
	defer close(release)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := newTestClient(t, Options{BaseURL: srv.URL, Token: "t"}).do(ctx, writeRequest)
	if !errors.Is(err, context.DeadlineExceeded) || srv.count() != 1 {
		t.Errorf("context: err = %v after %d requests", err, srv.count())
	}

	own := &http.Client{Transport: guard{t.Errorf}, Timeout: 20 * time.Millisecond}
	_, err = newTestClient(t, Options{BaseURL: srv.URL, HTTPClient: own, Token: "t"}).do(t.Context(), writeRequest)
	if !errors.Is(err, context.DeadlineExceeded) || srv.count() != 2 {
		t.Errorf("client timeout: err = %v after %d requests", err, srv.count())
	}
}
