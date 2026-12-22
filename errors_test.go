package nobitex

import (
	"context"
	"errors"
	"io"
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
		"7": 7 * time.Second, "0.5": 500 * time.Millisecond, "0": 0, "-3": 0, "soon": 0, "": 0, "NaN": 0,
		"1e300": 24 * time.Hour, "1e400": 24 * time.Hour, "99999999999999999999999": 24 * time.Hour, "-1e400": 0,
		"Tue, 22 Dec 2026 00:00:30 GMT": 30 * time.Second,
		"Mon, 21 Dec 2026 00:00:30 GMT": 0,
	} {
		if got := parseRetryAfter(value, now); got != want {
			t.Errorf("%q: got %v, want %v", value, got, want)
		}
	}
}

func TestOutcomeUnknown(t *testing.T) {
	const incomplete = `{"status":"ok","order":{"id":77,"type":"buy"}}`
	for _, tt := range []struct {
		name    string
		status  int
		body    string
		unknown bool
		text    string // expected in the error
		orderID int64
	}{
		{"redirect", 307, ``, true, "HTTP 307", 0},
		{"timeout of the server", 408, ``, true, "HTTP 408", 0},
		{"server error", 502, `<html>`, true, "HTTP 502", 0},
		{"server error that says failed", 500, `{"status":"failed","code":"UnexpectedError"}`, true, "HTTP 500", 0},
		{"no content", 204, ``, true, "may have taken effect", 0},
		{"empty", 200, ``, true, "may have taken effect", 0},
		{"page", 200, `<html>`, true, "may have taken effect", 0},
		{"no status", 200, `{"order":` + placedOrder + `}`, true, "may have taken effect", 25},
		{"null status", 200, `{"status":null,"order":` + placedOrder + `}`, true, "may have taken effect", 25},
		{"other status", 200, `{"status":"accepted","order":` + placedOrder + `}`, true, "HTTP 200", 0},
		{"ok without an order", 200, `{"status":"ok"}`, true, "was accepted", 0},
		{"incomplete order", 200, incomplete, true, "was accepted, but the response cannot be read (order 77)", 77},
		{"incomplete order, other layout", 200, "{ \"order\" : { \"type\":\"buy\", \"id\" : 77 },\n\"status\" : \"ok\" }", true, "was accepted", 77},
		{"list of orders", 200, `{"status":"ok","orders":[{"id":27},{"id":28}]}`, true, "was accepted", 27},
		{"bad request that says ok", 400, `{"status":"ok","order":` + placedOrder + `}`, true, "was accepted, but the response contradicts itself (order 25): HTTP 400: Bad Request", 25},
		{"not found that says success", 404, `{ "message":"m", "status" : "success" }`, true, "was accepted, but the response contradicts itself: HTTP 404: m", 0},
		{"cut off response that says ok", 422, `{"status": "ok", "order":{"id":2`, true, "was accepted, but", 0},
		{"forbidden that says ok", 403, `{"status":"ok"}`, true, "was accepted, but", 0},
		{"failed with an order", 200, `{"status":"failed","code":"X","order":` + placedOrder + `}`, true, "may have taken effect, but the response contradicts itself (order 25): HTTP 200: X", 25},
		{"failed with an order without id", 200, `{"status":"failed","order":{"type":"buy"}}`, true, "contradicts itself", 0},
		{"bad request with orders", 400, `{"status":"failed","orders":[` + placedOrder + `]}`, true, "contradicts itself", 25},

		{"refused", 200, `{"status":"failed","code":"SmallOrder"}`, false, "SmallOrder", 0},
		{"refused with a null order", 200, `{"status":"failed","code":"SmallOrder","order":null}`, false, "SmallOrder", 0},
		{"bad request", 400, `{"status":"failed","code":"ParseError"}`, false, "ParseError", 0},
		{"not allowed", 401, ``, false, "HTTP 401", 0},
		{"rate limit", 429, ``, false, "HTTP 429", 0},
	} {
		srv := replies(t, tt.status, tt.body)
		c := newTestClient(t, Options{BaseURL: srv.URL, Token: "t", MaxRetries: -1})
		order, err := c.PlaceOrder(t.Context(), limitBuy)
		if err == nil || order != nil {
			t.Errorf("%s: got %+v, %v", tt.name, order, err)
			continue
		}
		var decodeErr *DecodeError
		errors.As(err, &decodeErr)
		if errors.Is(err, ErrOutcomeUnknown) != tt.unknown || !strings.Contains(err.Error(), tt.text) ||
			strings.Contains(err.Error(), "accepted,") != strings.Contains(tt.text, "accepted") {
			t.Errorf("%s: unknown = %v, err = %v", tt.name, !tt.unknown, err)
		}
		if tt.orderID != 0 && (decodeErr == nil || decodeErr.OrderID != tt.orderID) {
			t.Errorf("%s: err = %+v, want order %d", tt.name, decodeErr, tt.orderID)
		}

		// A read changes nothing, so its outcome does not matter.
		if _, err := c.Order(t.Context(), OrderRef{ID: 1}); errors.Is(err, ErrOutcomeUnknown) {
			t.Errorf("%s: a read gave %v", tt.name, err)
		}
	}
}

func TestContradictionKeepsTheAPIError(t *testing.T) {
	srv := replies(t, 200, `{"status":"failed","code":"X","message":"m","order":`+placedOrder+`}`)
	c := newTestClient(t, Options{BaseURL: srv.URL, Token: "t"})
	_, err := c.PlaceOrder(t.Context(), limitBuy)
	var decodeErr *DecodeError
	if got := wantAPIError(t, err, 200, "X"); !errors.As(err, &decodeErr) || !strings.Contains(string(decodeErr.Body), `"id":25`) || got.Message != "m" {
		t.Errorf("err = %+v", err)
	}
	// Documented: a cancel that came too late contains the order.
	_, err = c.CancelOrder(t.Context(), OrderRef{ID: 25})
	if wantAPIError(t, err, 200, "X"); errors.As(err, &decodeErr) && errors.Is(err, ErrOutcomeUnknown) {
		t.Errorf("CancelOrder: err = %v", err)
	}
	// A read changes nothing.
	if _, err = c.Order(t.Context(), OrderRef{ID: 25}); errors.Is(err, ErrOutcomeUnknown) {
		t.Errorf("Order: err = %v", err)
	}
}

func TestOutcomeOfABrokenOffResponse(t *testing.T) {
	for _, tt := range []struct {
		body     string
		accepted bool
		orderID  int64
	}{
		{`{"status":"ok","order":{"id":77,"ty`, true, 77},
		{`{"status":"ok","order":{"id":77`, true, 0}, // digits can be missing
		{`{"status":"o`, false, 0},
		{`{"order":{"status":"ok","id":77,`, false, 77},
	} {
		srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
			w.Header().Set("Content-Length", "1000")
			_, _ = io.WriteString(w, tt.body)
		})
		_, err := newTestClient(t, Options{BaseURL: srv.URL, Token: "t"}).PlaceOrder(t.Context(), limitBuy)
		var decodeErr *DecodeError
		if !errors.As(err, &decodeErr) || !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, io.ErrUnexpectedEOF) ||
			decodeErr.OrderID != tt.orderID || strings.Contains(err.Error(), "was accepted") != tt.accepted {
			t.Errorf("%s: err = %v", tt.body, err)
		}
	}

	// The status is kept if the body of a refusal breaks off, and a 4xx is final.
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"status":"fa`)
	})
	_, err := newTestClient(t, Options{BaseURL: srv.URL}).do(t.Context(), readRequest)
	if wantAPIError(t, err, 400, ""); srv.count() != 1 {
		t.Errorf("%d requests, want 1", srv.count())
	}
}

func TestOutcomeWhenNothingWasSent(t *testing.T) {
	refused := replies(t, 502, "")
	for name, opts := range map[string]Options{
		"no credentials": {},
		"failed login":   {BaseURL: refused.URL, Username: "u", Password: "p"},
	} {
		if _, err := newTestClient(t, opts).PlaceOrder(t.Context(), limitBuy); err == nil || errors.Is(err, ErrOutcomeUnknown) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if refused.count() != 1 || refused.last(t).Target != "/auth/login/" {
		t.Errorf("sent %+v", refused.reqs)
	}
}

func TestErrorHidesSecrets(t *testing.T) {
	r := writeRequest
	r.query = url.Values{"q": {"signed-query"}}
	for name, opts := range map[string]Options{
		"api key": {APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey},
		"token":   {Token: "secret-token"},
		"login":   {Username: "user@example.com", Password: "hunter2", TOTPSecret: rfcSecret},
	} {
		opts.BaseURL = "http://127.0.0.1:1" // refuses connections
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
