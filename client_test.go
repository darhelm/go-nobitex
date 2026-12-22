package nobitex

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

var (
	readRequest  = request{method: http.MethodGet, path: "/read", retry: true}
	writeRequest = request{method: http.MethodPost, path: "/write", body: map[string]int{"a": 1}, private: true}
)

func TestGuardBlocksTheRealExchange(t *testing.T) {
	var reports int
	c := newTestClient(t, Options{
		MaxRetries: -1,
		HTTPClient: &http.Client{Transport: guard{func(string, ...any) { reports++ }}},
	})
	if _, err := c.do(t.Context(), readRequest); !errors.Is(err, errNotLoopback) || reports != 1 {
		t.Errorf("guarded client: err = %v, reports = %d", err, reports)
	}

	plain, err := NewClient(Options{MaxRetries: -1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.do(t.Context(), readRequest); !errors.Is(err, errNotLoopback) {
		t.Errorf("default client: err = %v", err)
	}
}

func TestNewClientZeroOptions(t *testing.T) {
	c, err := NewClient(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if c.baseURL != "https://apiv2.nobitex.ir" || c.http.Timeout != 10*time.Second || c.maxRetries != 2 {
		t.Errorf("baseURL %q, timeout %v, retries %d", c.baseURL, c.http.Timeout, c.maxRetries)
	}
}

func TestNewClientBadBaseURL(t *testing.T) {
	for _, bad := range []string{"apiv2.nobitex.ir", "ftp://x", "https://", "://", "https://x/?a=1", "https://x/#a", "https://u:p@x", "https://x?", "https://x#", "https://x/?", "https://x/#"} {
		if _, err := NewClient(Options{BaseURL: bad}); err == nil {
			t.Errorf("%q: want an error", bad)
		} else if strings.Contains(err.Error(), "u:p") {
			t.Errorf("the error shows the password: %v", err)
		}
	}
}

func TestNewClientTimeout(t *testing.T) {
	c, err := NewClient(Options{Timeout: 3 * time.Second})
	if err != nil || c.http.Timeout != 3*time.Second {
		t.Errorf("timeout = %v, %v", c.http.Timeout, err)
	}
	if _, err := NewClient(Options{Timeout: -1}); err == nil {
		t.Error("negative timeout: want an error")
	}
}

func TestCallerHTTPClientUnchanged(t *testing.T) {
	own := &http.Client{Transport: guard{t.Errorf}, Timeout: time.Second}
	c := newTestClient(t, Options{HTTPClient: own, Timeout: time.Minute})
	if own.CheckRedirect != nil || own.Timeout != time.Second {
		t.Error("the caller's client was changed")
	}
	if c.http.Timeout != time.Second {
		t.Errorf("the caller's timeout was not used: %v", c.http.Timeout)
	}
}

func TestBaseURLTrailingSlash(t *testing.T) {
	srv := replies(t, 200, `{}`)
	c := newTestClient(t, Options{BaseURL: srv.URL + "/"})
	if _, err := c.do(t.Context(), readRequest); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/read", "")
}

func TestBadUserAgentIsRefused(t *testing.T) {
	for _, bad := range []string{"MyBot\n", "a\r\nX: y", "a\x00", "a\x7f"} {
		if _, err := NewClient(Options{UserAgent: bad}); err == nil || !strings.Contains(err.Error(), "UserAgent") {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
	srv := replies(t, 200, `{}`)
	c := newTestClient(t, Options{BaseURL: srv.URL, UserAgent: "My Bot/1.0 (ربات)"})
	if _, err := c.do(t.Context(), readRequest); err != nil {
		t.Error(err)
	}
}

func TestUserAgent(t *testing.T) {
	for in, want := range map[string]string{
		"":                    "TraderBot/go-nobitex-" + Version(),
		"MyBot-1.0":           "TraderBot/MyBot-1.0",
		"TraderBot/MyBot-1.0": "TraderBot/MyBot-1.0",
	} {
		srv := replies(t, 200, `{}`)
		c := newTestClient(t, Options{BaseURL: srv.URL, UserAgent: in})
		if _, err := c.do(t.Context(), readRequest); err != nil {
			t.Fatal(err)
		}
		if got := srv.last(t).Header.Get("User-Agent"); got != want {
			t.Errorf("UserAgent %q sent %q, want %q", in, got, want)
		}
	}
}

func TestPrivateWithoutCredentials(t *testing.T) {
	srv := replies(t, 200, `{}`)
	c := newTestClient(t, Options{BaseURL: srv.URL})
	if _, err := c.do(t.Context(), writeRequest); !errors.Is(err, ErrNoCredentials) {
		t.Errorf("err = %v", err)
	}
	if srv.count() != 0 {
		t.Errorf("%d requests were sent", srv.count())
	}
}

func TestRetryReads(t *testing.T) {
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request, n int) {
		if n < 3 {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, `{"n":3}`)
	})
	c := newTestClient(t, Options{BaseURL: srv.URL})
	body, err := c.do(t.Context(), readRequest)
	if err != nil || string(body) != `{"n":3}` {
		t.Errorf("got %s, %v", body, err)
	}
	if srv.count() != 3 {
		t.Errorf("%d requests, want 3", srv.count())
	}
}

func TestRetryLimits(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		retries int
		want    int
	}{
		{"default", 503, 0, 3},
		{"custom", 500, 4, 5},
		{"disabled", 503, -1, 1},
		{"client errors are final", 400, 0, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := replies(t, tt.status, `{}`)
			c := newTestClient(t, Options{BaseURL: srv.URL, MaxRetries: tt.retries})
			_, err := c.do(t.Context(), readRequest)
			wantAPIError(t, err, tt.status, "")
			if srv.count() != tt.want {
				t.Errorf("%d requests, want %d", srv.count(), tt.want)
			}
		})
	}
}

func TestRetryAfterBrokenConnection(t *testing.T) {
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request, n int) {
		if n == 1 {
			panic(http.ErrAbortHandler)
		}
		_, _ = io.WriteString(w, `{}`)
	})
	c := newTestClient(t, Options{BaseURL: srv.URL})
	if _, err := c.do(t.Context(), readRequest); err != nil {
		t.Error(err)
	}
}

func TestRetryAfterHonoured(t *testing.T) {
	// The body is the documented one, with a shorter wait.
	const body = `{"status":"failed","code":"TooManyRequests","message":"m","backOff":0.04,"limit":60}`
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request, n int) {
		if n == 1 {
			w.WriteHeader(429)
			_, _ = io.WriteString(w, body)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	})
	c := newTestClient(t, Options{BaseURL: srv.URL})
	start := time.Now()
	if _, err := c.do(t.Context(), readRequest); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < 40*time.Millisecond {
		t.Errorf("retried after %v, the server asked for 40ms", waited)
	}
}

func TestLongRetryAfterIsReturned(t *testing.T) {
	srv := replies(t, 429, `{"status":"failed","code":"TooManyRequests","backOff":120}`)
	c := newTestClient(t, Options{BaseURL: srv.URL})
	_, err := c.do(t.Context(), readRequest)
	if got := wantAPIError(t, err, 429, "TooManyRequests"); got.RetryAfter != 2*time.Minute {
		t.Errorf("RetryAfter = %v", got.RetryAfter)
	}
	if !errors.Is(err, ErrRateLimited) || srv.count() != 1 {
		t.Errorf("err = %v after %d requests", err, srv.count())
	}

	// A deadline before the end of the wait also ends it at once.
	srv = replies(t, 429, `{"backOff":5}`)
	c = newTestClient(t, Options{BaseURL: srv.URL})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	start := time.Now()
	if _, err := c.do(ctx, readRequest); !errors.Is(err, ErrRateLimited) || time.Since(start) > 500*time.Millisecond {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
}

func TestRetryAfterOverflowIsTooLong(t *testing.T) {
	for _, body := range []string{`{"backOff":1e400}`, `{"backOff":"1e400"}`, `{"backOff":99999999999999999999999}`} {
		srv := replies(t, 429, body)
		_, err := newTestClient(t, Options{BaseURL: srv.URL}).do(t.Context(), readRequest)
		if got := wantAPIError(t, err, 429, ""); got.RetryAfter != 24*time.Hour || srv.count() != 1 {
			t.Errorf("%s: RetryAfter = %v after %d requests", body, got.RetryAfter, srv.count())
		}
	}
}

func TestNoRetryWhenNotRead(t *testing.T) {
	for _, status := range []int{429, 500, 503} {
		srv := replies(t, status, `{}`)
		c := newTestClient(t, Options{BaseURL: srv.URL, Token: "t"})
		_, err := c.do(t.Context(), writeRequest)
		wantAPIError(t, err, status, "")
		if srv.count() != 1 {
			t.Errorf("status %d: %d requests, want 1", status, srv.count())
		}
	}
}

func TestContextCancelStopsRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.WriteHeader(503)
		time.AfterFunc(10*time.Millisecond, cancel)
	})
	c := newTestClient(t, Options{BaseURL: srv.URL, MaxRetries: 50})
	c.backoff = time.Hour
	start := time.Now()
	_, err := c.do(ctx, readRequest)
	if !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
}

func TestResponseTooLarge(t *testing.T) {
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		chunk := bytes.Repeat([]byte(" "), 1<<20)
		for range maxResponseBytes>>20 + 1 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	c := newTestClient(t, Options{BaseURL: srv.URL})
	if _, err := c.do(t.Context(), readRequest); !errors.Is(err, errTooLarge) {
		t.Errorf("err = %v", err)
	}
	if srv.count() != 1 {
		t.Errorf("%d requests, want 1", srv.count())
	}
}

func TestTruncatedResponseToWriteIsKept(t *testing.T) {
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"status":"ok","order":{"id":77,`)
	})
	c := newTestClient(t, Options{BaseURL: srv.URL, Token: "t"})
	_, err := c.do(t.Context(), writeRequest)
	var decodeErr *DecodeError
	if !errors.As(err, &decodeErr) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(string(decodeErr.Body), `"id":77`) || decodeErr.OrderID != 77 || !strings.Contains(err.Error(), "was accepted") {
		t.Errorf("err = %v, body = %s", err, decodeErr.Body)
	}
	if srv.count() != 1 {
		t.Errorf("%d requests, want 1", srv.count())
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	other := replies(t, 200, `{}`)
	for _, target := range []string{other.URL + "/steal", "/elsewhere"} {
		for _, r := range []request{readRequest, writeRequest} {
			r.private = true
			srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request, _ int) {
				http.Redirect(w, r, target, http.StatusTemporaryRedirect)
			})
			// The caller's own redirect policy must not bring it back.
			own := &http.Client{Transport: guard{t.Errorf}, CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
			c := newTestClient(t, Options{BaseURL: srv.URL, HTTPClient: own, APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey})
			_, err := c.do(t.Context(), r)
			wantAPIError(t, err, http.StatusTemporaryRedirect, "")
			if srv.count() != 1 {
				t.Errorf("%s to %s: %d requests, want 1", r.method, target, srv.count())
			}
		}
	}
	if other.count() != 0 {
		t.Errorf("the other host got %d requests", other.count())
	}
}
