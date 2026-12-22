package nobitex

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The key pair is the sample printed in the API docs:
// https://apidocs.nobitex.ir/api_key/create-api-key
const (
	docsPrivateKey = "S5y19KewZzheCWCO4xqMcwwvtR8vQ-hHjE_cdjz-XxE="
	docsPublicKey  = "5XOCQZSPLQM4MiLzuUnZoBuqgYgTKl40W2X5j1pxfIA="
)

// rfcSecret is the SHA-1 key of the RFC 6238 test vectors.
const rfcSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

func TestCredentialOptions(t *testing.T) {
	key := Options{APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey}
	valid := map[string]Options{
		"none":                {},
		"api key":             key,
		"api key, no padding": {APIPublicKey: docsPublicKey, APIPrivateKey: strings.TrimRight(docsPrivateKey, "=")},
		"token":               {Token: "t"},
		"login":               {Username: "u", Password: "p"},
		"login with TOTP":     {Username: "u", Password: "p", TOTPSecret: rfcSecret},
	}
	for name, opts := range valid {
		if _, err := NewClient(opts); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	both := key
	both.Token = "t"
	invalid := map[string]Options{
		"public key only":    {APIPublicKey: docsPublicKey},
		"private key only":   {APIPrivateKey: docsPrivateKey},
		"swapped keys":       {APIPublicKey: docsPrivateKey, APIPrivateKey: docsPublicKey},
		"short private key":  {APIPublicKey: docsPublicKey, APIPrivateKey: "c2hvcnQ="},
		"private not base64": {APIPublicKey: docsPublicKey, APIPrivateKey: "!!!"},
		"line break in key":  {APIPublicKey: docsPublicKey[:9] + "\n" + docsPublicKey[9:], APIPrivateKey: docsPrivateKey},
		"space in key":       {APIPublicKey: docsPublicKey[:9] + " " + docsPublicKey[9:], APIPrivateKey: docsPrivateKey},
		"break in private":   {APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey[:9] + "\r\n" + docsPrivateKey[9:]},
		"api key and token":  both,
		"token and login":    {Token: "t", Username: "u", Password: "p"},
		"username only":      {Username: "u"},
		"password only":      {Password: "p"},
		"TOTP without login": {TOTPSecret: rfcSecret},
		"TOTP with token":    {Token: "t", TOTPSecret: rfcSecret},
		"bad TOTP secret":    {Username: "u", Password: "p", TOTPSecret: "not-base32-0189"},
		"token with newline": {Token: "t\nX: y"},
		"captcha, no login":  {Captcha: func(context.Context) (Captcha, error) { return Captcha{}, nil }},
		"remember, no login": {RememberLogin: true},
	}
	for name, opts := range invalid {
		_, err := NewClient(opts)
		if err == nil {
			t.Errorf("%s: want an error", name)
			continue
		}
		for _, secret := range []string{docsPrivateKey, "!!!", "c2hvcnQ=", "not-base32-0189", "X: y"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error contains a secret: %v", name, err)
			}
		}
	}
}

// verifySignature checks a request as the server would, over the raw bytes.
func verifySignature(s sent) error {
	public, err := base64.URLEncoding.DecodeString(s.Header.Get("Nobitex-Key"))
	if err != nil {
		return err
	}
	signature, err := base64.URLEncoding.DecodeString(s.Header.Get("Nobitex-Signature"))
	if err != nil {
		return err
	}
	timestamp := s.Header.Get("Nobitex-Timestamp")
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || time.Since(time.Unix(unix, 0)).Abs() > 30*time.Second {
		return fmt.Errorf("timestamp %q", timestamp)
	}
	if !ed25519.Verify(public, []byte(timestamp+s.Method+s.uri+s.Body), signature) {
		return errors.New("bad signature")
	}
	return nil
}

func TestSignature(t *testing.T) {
	srv := replies(t, 200, `{}`)
	c := newTestClient(t, Options{BaseURL: srv.URL, APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey})
	for name, r := range map[string]request{
		"get":               {method: "GET", path: "/users/profile"},
		"get with query":    {method: "GET", path: "/market/orders/list", query: url.Values{"fromId": {"123"}, "x": {"a b,c&d/é"}}},
		"escaped path":      {method: "GET", path: "/v2/trades/A%2FB"},
		"post":              {method: "POST", path: "/market/orders/cancel-old", body: map[string]any{"hours": 2.4, "s": "<&>é"}},
		"post without body": {method: "POST", path: "/x"},
	} {
		r.private = true
		if _, err := c.do(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		got := srv.last(t)
		if err := verifySignature(got); err != nil {
			t.Errorf("%s: %s %s %s: %v", name, got.Method, got.Target, got.Body, err)
		}
		if got.Header.Get("Nobitex-Key") != docsPublicKey || got.Header.Get("Authorization") != "" || got.Header.Get("X-TOTP") != "" {
			t.Errorf("%s: headers %v", name, got.Header)
		}
	}
}

func TestSignatureKnownValue(t *testing.T) {
	auth, err := newKeyAuth(docsPublicKey, docsPrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	auth.now = func() time.Time { return time.Unix(1797896509, 999) }
	req, _ := http.NewRequest("POST", "https://example.test/market/orders/cancel-old?a=1", nil)
	if err := auth.authorize(t.Context(), req, []byte(`{"hours":2.4}`)); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Nobitex-Timestamp"); got != "1797896509" {
		t.Errorf("timestamp = %q", got)
	}
	public, _ := base64.URLEncoding.DecodeString(docsPublicKey)
	signature, _ := base64.URLEncoding.DecodeString(req.Header.Get("Nobitex-Signature"))
	if !ed25519.Verify(public, []byte(`1797896509POST/market/orders/cancel-old?a=1{"hours":2.4}`), signature) {
		t.Error("the signature does not match the documented payload")
	}
}

func TestEveryAttemptIsSignedAgain(t *testing.T) {
	srv := replies(t, 503, "")
	c := newTestClient(t, Options{BaseURL: srv.URL, APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey})
	auth := c.auth().(*keyAuth)
	clock := time.Unix(1797896509, 0)
	auth.now = func() time.Time { clock = clock.Add(time.Second); return clock }
	r := readRequest
	r.private = true
	if _, err := c.do(t.Context(), r); err == nil {
		t.Fatal("want an error")
	}
	seen := map[string]bool{}
	for _, s := range srv.reqs {
		seen[s.Header.Get("Nobitex-Timestamp")] = true
	}
	if len(seen) != 3 {
		t.Errorf("%d timestamps in 3 attempts", len(seen))
	}
}

func TestTokenHeader(t *testing.T) {
	srv := replies(t, 200, `{}`)
	c := newTestClient(t, Options{BaseURL: srv.URL, Token: "abc"})
	if _, err := c.do(t.Context(), writeRequest); err != nil {
		t.Fatal(err)
	}
	if got := srv.last(t).Header.Get("Authorization"); got != "Token abc" {
		t.Errorf("Authorization = %q", got)
	}
}

func TestPublicRequestsCarryNoCredentials(t *testing.T) {
	for _, opts := range []Options{
		{Token: "abc"},
		{APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey},
		{Username: "u", Password: "p", TOTPSecret: rfcSecret},
	} {
		srv := replies(t, 200, `{}`)
		opts.BaseURL = srv.URL
		if _, err := newTestClient(t, opts).do(t.Context(), readRequest); err != nil {
			t.Fatal(err)
		}
		h := srv.last(t).Header
		if srv.count() != 1 || h.Get("Authorization")+h.Get("Nobitex-Key")+h.Get("Nobitex-Signature")+h.Get("X-TOTP") != "" {
			t.Errorf("%d requests, headers %v", srv.count(), h)
		}
	}
}

// loginServer hands out token-1, token-2, ... and echoes the Authorization
// header of other requests. reject is called first and may answer itself.
func loginServer(t *testing.T, reject func(w http.ResponseWriter, r *http.Request) bool) (srv *recorder, logins func() int) {
	var mu sync.Mutex
	n := 0
	srv = newRecorder(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		login := r.URL.Path == "/auth/login/"
		mu.Lock()
		if login {
			n++
		}
		token := fmt.Sprintf("token-%d", n)
		mu.Unlock()
		if reject != nil && reject(w, r) {
			return
		}
		if login {
			_, _ = fmt.Fprintf(w, `{"status":"success","key":%q,"device":"d","expiresIn":14400}`, token)
			return
		}
		_, _ = fmt.Fprintf(w, `{"auth":%q}`, r.Header.Get("Authorization"))
	})
	return srv, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func loginRequest(t *testing.T, srv *recorder) (map[string]string, http.Header) {
	t.Helper()
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, s := range srv.reqs {
		if s.Target == "/auth/login/" {
			var body map[string]string
			if err := json.Unmarshal([]byte(s.Body), &body); err != nil {
				t.Fatal(err)
			}
			return body, s.Header
		}
	}
	t.Fatal("no login was sent")
	return nil, nil
}

func TestConcurrentFirstCallLogsInOnce(t *testing.T) {
	srv, logins := loginServer(t, nil)
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
	if srv.count() != 0 {
		t.Error("NewClient sent a request")
	}
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			body, err := c.do(t.Context(), writeRequest)
			if err != nil || string(body) != `{"auth":"Token token-1"}` {
				t.Errorf("got %s, %v", body, err)
			}
		})
	}
	wg.Wait()
	if logins() != 1 {
		t.Errorf("%d logins, want 1", logins())
	}
}

func TestLoginRequest(t *testing.T) {
	solver := func(context.Context) (Captcha, error) {
		return Captcha{Response: "solved", Type: "arcaptcha", Key: "k"}, nil
	}
	tests := []struct {
		name string
		opts Options
		body map[string]string
		totp bool
	}{
		{"password only", Options{}, map[string]string{"username": "u", "password": "p", "captcha": "api"}, false},
		{"TOTP", Options{TOTPSecret: rfcSecret}, map[string]string{"username": "u", "password": "p", "captcha": "api"}, true},
		{"captcha and remember", Options{Captcha: solver, RememberLogin: true},
			map[string]string{"username": "u", "password": "p", "captcha": "solved", "captchaType": "arcaptcha", "key": "k", "remember": "yes"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := loginServer(t, nil)
			tt.opts.BaseURL, tt.opts.Username, tt.opts.Password = srv.URL, "u", "p"
			if _, err := newTestClient(t, tt.opts).do(t.Context(), writeRequest); err != nil {
				t.Fatal(err)
			}
			body, header := loginRequest(t, srv)
			if fmt.Sprint(body) != fmt.Sprint(tt.body) {
				t.Errorf("body = %v, want %v", body, tt.body)
			}
			if code := header.Get("X-TOTP"); (len(code) == 6) != tt.totp || !tt.totp && code != "" {
				t.Errorf("X-TOTP = %q", code)
			}
		})
	}
}

func TestExpiredTokenRenewed(t *testing.T) {
	srv, logins := loginServer(t, nil)
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
	auth := c.auth().(*loginAuth)
	clock := time.Now()
	auth.now = func() time.Time { return clock }
	for _, step := range []struct {
		after time.Duration
		want  string
	}{{0, "token-1"}, {3*time.Hour + 58*time.Minute, "token-1"}, {90 * time.Second, "token-2"}} {
		clock = clock.Add(step.after)
		body, err := c.do(t.Context(), writeRequest)
		if err != nil || string(body) != `{"auth":"Token `+step.want+`"}` {
			t.Errorf("after %v: got %s, %v, want %s", step.after, body, err, step.want)
		}
	}
	if logins() != 2 {
		t.Errorf("%d logins, want 2", logins())
	}
}

func TestRejectedTokenIsRenewed(t *testing.T) {
	rejectFirst := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") == "Token token-1" {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"detail":"Invalid token."}`)
			return true
		}
		return false
	}
	setup := func(t *testing.T, age time.Duration) (*Client, func() int, *recorder) {
		srv, logins := loginServer(t, rejectFirst)
		c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
		clock := time.Now()
		auth := c.auth().(*loginAuth)
		auth.now = func() time.Time { return clock }
		if _, err := auth.current(t.Context()); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(age)
		return c, logins, srv
	}
	read := readRequest
	read.private = true

	t.Run("a read is sent again", func(t *testing.T) {
		c, logins, _ := setup(t, time.Hour)
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if body, err := c.do(t.Context(), read); err != nil || string(body) != `{"auth":"Token token-2"}` {
					t.Errorf("got %s, %v", body, err)
				}
			})
		}
		wg.Wait()
		if logins() != 2 {
			t.Errorf("%d logins, want 2", logins())
		}
	})
	t.Run("a write is not sent again", func(t *testing.T) {
		c, logins, srv := setup(t, time.Hour)
		if _, err := c.do(t.Context(), writeRequest); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("err = %v", err)
		}
		if srv.count() != 2 || logins() != 1 {
			t.Errorf("%d requests, %d logins", srv.count(), logins())
		}
		if _, err := c.do(t.Context(), writeRequest); err != nil || logins() != 2 {
			t.Errorf("next call: %v, %d logins", err, logins())
		}
	})
	t.Run("a new token is not replaced", func(t *testing.T) {
		// Otherwise a missing permission would cause a login for every call.
		c, logins, _ := setup(t, time.Second)
		if _, err := c.do(t.Context(), read); !errors.Is(err, ErrUnauthorized) || logins() != 1 {
			t.Errorf("err = %v, %d logins", err, logins())
		}
	})
}

func TestFailedLoginIsNotRepeatedAtOnce(t *testing.T) {
	srv, logins := loginServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(403)
		_, _ = io.WriteString(w, `{"code":"InvalidCaptcha","non_field_errors":["bad captcha"]}`)
		return true
	})
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
	auth := c.auth().(*loginAuth)
	clock := time.Now()
	auth.now = func() time.Time { return clock }
	for range 3 {
		_, err := c.do(t.Context(), readPrivate())
		if got := wantAPIError(t, err, 403, "InvalidCaptcha"); got.Message != "bad captcha" || !strings.Contains(err.Error(), "login") {
			t.Errorf("err = %v", err)
		}
	}
	if logins() != 1 {
		t.Errorf("%d logins, want 1", logins())
	}
	clock = clock.Add(loginCooldown + time.Second)
	if _, err := c.do(t.Context(), readPrivate()); err == nil || logins() != 2 {
		t.Errorf("after the pause: %v, %d logins", err, logins())
	}
}

func TestCredentialsWithALineBreakAreRejected(t *testing.T) {
	for _, end := range []string{"\r", "\n", "\r\n", " ", "\t"} {
		for name, opts := range map[string]Options{
			"APIPublicKey":  {APIPublicKey: docsPublicKey + end, APIPrivateKey: docsPrivateKey},
			"APIPrivateKey": {APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey + end},
			"Token":         {Token: "s3cret" + end},
		} {
			_, err := NewClient(opts)
			if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "space") || errors.Is(err, ErrOutcomeUnknown) ||
				strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), docsPublicKey) || strings.Contains(err.Error(), docsPrivateKey) {
				t.Errorf("%s with %q: err = %v", name, end, err)
			}
		}
	}
}

func TestFailedLoginIsShared(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	for name, handler := range map[string]http.HandlerFunc{
		"page":           func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>maintenance</html>") },
		"no token":       func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"status":"success"}`) },
		"wrong password": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) },
		"timeout":        func(http.ResponseWriter, *http.Request) { <-release },
		"broken":         func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request, _ int) { handler(w, r) })
		c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p", TOTPSecret: rfcSecret,
			HTTPClient: &http.Client{Transport: guard{t.Errorf}, Timeout: 40 * time.Millisecond}})
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				_, err := c.Balance(t.Context(), "btc")
				if err == nil || errors.Is(err, ErrUnauthorized) != (name == "wrong password") {
					t.Errorf("%s: err = %v", name, err)
				}
			})
		}
		wg.Wait()
		if srv.count() != 1 {
			t.Errorf("%s: 20 calls caused %d logins, want 1", name, srv.count())
		}
	}
}

func TestLoginAfterACallerGaveUp(t *testing.T) {
	first := make(chan struct{})
	srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 1 {
			close(first)
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, `{"status":"success","key":"k","expiresIn":14400}`)
	})
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p", TOTPSecret: rfcSecret})
	auth := c.auth().(*loginAuth)
	// The clock starts 30 ms before the next TOTP code.
	started := time.Now()
	auth.now = func() time.Time { return time.Unix(1234567890, 0).Add(-30*time.Millisecond + time.Since(started)) }

	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-first; cancel() }()
	if _, err := auth.current(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	// A code works only once, so the next login waits, but not longer than its caller.
	short, cancelShort := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancelShort()
	if _, err := auth.current(short); !errors.Is(err, context.DeadlineExceeded) || srv.count() != 1 {
		t.Errorf("err = %v after %d logins", err, srv.count())
	}
	if token, err := auth.current(t.Context()); err != nil || token != "k" || srv.count() != 2 {
		t.Fatalf("got %q, %v after %d logins", token, err, srv.count())
	}
	if a, b := srv.reqs[0].Header.Get("X-TOTP"), srv.reqs[1].Header.Get("X-TOTP"); a == b || b != "005924" {
		t.Errorf("sent the codes %q and %q", a, b)
	}
}

func TestFailedLoginResponseIsNotKept(t *testing.T) {
	for body, statuses := range map[string][]int{
		`{"status":"mfa","key":"s3cret"}`:                      {200, 302, 400, 401, 403, 429, 500},
		`{"status":"ok","key":"s3cret","message":"try again"}`: {302, 400, 401, 403, 429, 500},
		`<html>s3cret`: {302, 400, 401, 403, 429, 500},
	} {
		for _, status := range statuses {
			srv := replies(t, status, body)
			_, err := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"}).Balance(t.Context(), "btc")
			if got := wantAPIError(t, err, status, ""); len(got.Body) != 0 || strings.Contains(fmt.Sprintf("%+v %#v %v", got, got, err), "s3cret") {
				t.Errorf("err = %+v", got)
			}
		}
	}
}

func readPrivate() request {
	r := readRequest
	r.private = true
	return r
}

func TestLoginIsNeverRetried(t *testing.T) {
	srv, logins := loginServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(503)
		return true
	})
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
	_, err := c.do(t.Context(), readPrivate())
	wantAPIError(t, err, 503, "")
	if logins() != 1 {
		t.Errorf("%d logins, want 1", logins())
	}
}

func TestEveryLoginUsesANewTOTPCode(t *testing.T) {
	srv, _ := loginServer(t, nil)
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p", TOTPSecret: rfcSecret})
	auth := c.auth().(*loginAuth)
	// The times and codes are test vectors of RFC 6238.
	for _, step := range []struct {
		unix int64
		code string
	}{{1111111109, "081804"}, {1234567890, "005924"}} {
		auth.now = func() time.Time { return time.Unix(step.unix, 0) }
		auth.token = ""
		if _, err := auth.current(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := srv.last(t).Header.Get("X-TOTP"); got != step.code {
			t.Errorf("X-TOTP at %d = %q, want %q", step.unix, got, step.code)
		}
	}
}

func TestUnreadableLoginResponseIsNotQuoted(t *testing.T) {
	const secret = "99999999999999999999"
	srv := replies(t, 200, `{"status":"success","key":"t","expiresIn":`+secret+`}`)
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
	_, err := c.do(t.Context(), readPrivate())
	if err == nil || strings.Contains(fmt.Sprintf("%v %+v", err, err), secret) {
		t.Errorf("err = %v", err)
	}
}

func TestLoginTokenThatCannotBeSent(t *testing.T) {
	for _, key := range []string{`abc\ndef-s3cret`, `s3cret\u0000`, `a s3cret`} {
		srv := replies(t, 200, `{"status":"success","key":"`+key+`","expiresIn":14400}`)
		c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
		_, err := c.PlaceOrder(t.Context(), limitBuy)
		if err == nil || errors.Is(err, ErrOutcomeUnknown) || !strings.Contains(err.Error(), "token") || strings.Contains(err.Error(), "s3cret") || srv.count() != 1 {
			t.Errorf("%s: err = %v after %d requests", key, err, srv.count())
		}
	}
}

func TestLoginResponseWithoutToken(t *testing.T) {
	const challenge = `{"status":"ok","mfaToken":"secret-mfa","mfaMethod":2}`
	srv := replies(t, 200, challenge)
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
	_, err := c.do(t.Context(), readPrivate())
	if err == nil || strings.Contains(fmt.Sprintf("%v %+v", err, err), "secret-mfa") {
		t.Errorf("err = %v", err)
	}
	var decodeErr *DecodeError
	if errors.As(err, &decodeErr) && len(decodeErr.Body) > 0 {
		t.Error("the error keeps the login response")
	}
}

func TestCaptchaErrorIsReturned(t *testing.T) {
	srv, logins := loginServer(t, nil)
	broken := errors.New("solver is down")
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p",
		Captcha: func(context.Context) (Captcha, error) { return Captcha{}, broken }})
	if _, err := c.do(t.Context(), readPrivate()); !errors.Is(err, broken) || logins() != 0 {
		t.Errorf("err = %v, %d logins", err, logins())
	}
}

func TestWaitingForALoginHonoursTheContext(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	srv, _ := loginServer(t, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/auth/login/" {
			close(started)
			<-release
		}
		return false
	})
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
	done := make(chan error)
	go func() { _, err := c.do(t.Context(), writeRequest); done <- err }()
	<-started

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := c.do(ctx, writeRequest); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestTOTPCode(t *testing.T) {
	// RFC 6238, appendix B, SHA-1, cut to 6 digits.
	for unix, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 20000000000: "353130"} {
		key, err := parseTOTPSecret(rfcSecret)
		if err != nil {
			t.Fatal(err)
		}
		if got := totpCode(key, time.Unix(unix, 0)); got != want {
			t.Errorf("time %d: got %s, want %s", unix, got, want)
		}
	}
	want, _ := parseTOTPSecret("MFRGGZDFMZTWQ===")
	for _, secret := range []string{"MFRGGZDFMZTWQ", " mfrggzdfmztwq ", "mfrg gzdf mztw q"} {
		if got, err := parseTOTPSecret(secret); err != nil || string(got) != string(want) || len(got) == 0 {
			t.Errorf("%q: got %q, %v", secret, got, err)
		}
	}
}

func TestTimeoutWhileReadingALoginResponse(t *testing.T) {
	release := make(chan struct{})
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"status":"success","key":"secret-key`)
		w.(http.Flusher).Flush()
		<-release
	})
	defer close(release)
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, err := c.do(ctx, writeRequest)
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "secret-key") {
		t.Errorf("err = %v", err)
	}
	var decodeErr *DecodeError
	if errors.As(err, &decodeErr) && len(decodeErr.Body) != 0 {
		t.Error("the error keeps the login response")
	}
}
