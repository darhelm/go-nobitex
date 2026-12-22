package nobitex

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// Token lifetimes, used if the login response has none.
	loginLifetime    = 4 * time.Hour
	rememberLifetime = 30 * 24 * time.Hour

	// loginCooldown is how long a failed login is remembered. Nobitex allows
	// 30 logins in 10 minutes, and blocks the IP address after too many failures.
	loginCooldown = 30 * time.Second

	// minTokenAge protects from a login for every call when a new token is
	// rejected for another reason than its age.
	minTokenAge = time.Minute
)

// Captcha is the answer to a login captcha.
type Captcha struct {
	Response string

	// Type names the captcha provider, such as "arcaptcha". Optional.
	Type string

	// Key is only used by the provider "django-captcha".
	Key string
}

// authenticator adds credentials to requests.
type authenticator interface {
	// authorize adds headers to req. body is the exact body of req.
	authorize(ctx context.Context, req *http.Request, body []byte) error

	// rejected is called when req got a 401. It reports whether another attempt
	// would use new credentials.
	rejected(ctx context.Context, req *http.Request) bool
}

var errSpace = errors.New("has a space, a line break or another character that cannot be sent")

func hasSpace(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}

func newAuthenticator(c *Client, opts Options) (authenticator, error) {
	hasKey := opts.APIPublicKey != "" || opts.APIPrivateKey != ""
	hasToken := opts.Token != ""
	hasLogin := opts.Username != "" || opts.Password != ""

	for _, field := range []struct{ name, value string }{
		{"APIPublicKey", opts.APIPublicKey}, {"APIPrivateKey", opts.APIPrivateKey}, {"Token", opts.Token},
		{"Username", opts.Username}, {"Password", opts.Password}, {"TOTPSecret", opts.TOTPSecret},
	} {
		if field.value == hidden {
			return nil, fmt.Errorf("%s is %q: Options written as JSON do not contain the credentials", field.name, hidden)
		}
	}

	switch {
	case hasKey && hasToken, hasKey && hasLogin, hasToken && hasLogin:
		return nil, errors.New("set only one of APIPublicKey with APIPrivateKey, Token, or Username with Password")
	case !hasLogin && (opts.TOTPSecret != "" || opts.Captcha != nil || opts.RememberLogin):
		return nil, errors.New("TOTPSecret, Captcha and RememberLogin need Username and Password")
	case hasKey:
		return newKeyAuth(opts.APIPublicKey, opts.APIPrivateKey)
	case hasToken:
		if hasSpace(opts.Token) {
			return nil, fmt.Errorf("Token %w", errSpace)
		}
		return tokenAuth(opts.Token), nil
	case hasLogin:
		return newLoginAuth(c, opts)
	}
	return nil, nil
}

// keyAuth signs requests with an API key.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/api_key/api-key-guide
type keyAuth struct {
	publicKey  string
	privateKey ed25519.PrivateKey
	now        func() time.Time
}

func newKeyAuth(public, private string) (*keyAuth, error) {
	if public == "" || private == "" {
		return nil, errors.New("APIPublicKey and APIPrivateKey must both be set")
	}
	publicBytes, err := decodeKey(public)
	if err != nil {
		return nil, fmt.Errorf("APIPublicKey %w", err)
	}
	seed, err := decodeKey(private)
	if err != nil {
		return nil, fmt.Errorf("APIPrivateKey %w", err)
	}
	key := ed25519.NewKeyFromSeed(seed)
	if !key.Public().(ed25519.PublicKey).Equal(ed25519.PublicKey(publicBytes)) {
		return nil, errors.New("APIPublicKey and APIPrivateKey do not belong together")
	}
	return &keyAuth{publicKey: public, privateKey: key, now: time.Now}, nil
}

func decodeKey(s string) ([]byte, error) {
	if hasSpace(s) {
		return nil, errSpace
	}
	key, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil || len(key) != 32 {
		return nil, errors.New("is not a 32-byte key in URL-safe Base64")
	}
	return key, nil
}

func (a *keyAuth) authorize(_ context.Context, req *http.Request, body []byte) error {
	timestamp := strconv.FormatInt(a.now().Unix(), 10)
	payload := append([]byte(timestamp+req.Method+req.URL.RequestURI()), body...)
	req.Header.Set("Nobitex-Key", a.publicKey)
	req.Header.Set("Nobitex-Timestamp", timestamp)
	req.Header.Set("Nobitex-Signature", base64.URLEncoding.EncodeToString(ed25519.Sign(a.privateKey, payload)))
	return nil
}

func (a *keyAuth) rejected(context.Context, *http.Request) bool { return false }

// tokenAuth sends a fixed token.
type tokenAuth string

func (a tokenAuth) authorize(_ context.Context, req *http.Request, _ []byte) error {
	setToken(req, string(a))
	return nil
}

func (a tokenAuth) rejected(context.Context, *http.Request) bool { return false }

func setToken(req *http.Request, token string) { req.Header.Set("Authorization", "Token "+token) }

// loginAuth logs in when a token is needed.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/auth/%D9%88%D8%B1%D9%88%D8%AF-%D9%86%D8%B3%D8%AE%D9%87-%D9%82%D8%AF%DB%8C%D9%85
type loginAuth struct {
	client             *Client
	username, password string
	totpKey            []byte // nil without two-factor authentication
	remember           bool
	captcha            func(context.Context) (Captcha, error)
	now                func() time.Time

	// lock guards the fields below and is held during a login, so concurrent
	// calls share one. It is a channel so that waiting can be canceled.
	lock        chan struct{}
	token       string
	issued      time.Time
	expires     time.Time
	failure     error // the last login, if it failed
	failedUntil time.Time
	codeStep    int64 // of the last TOTP code that was sent
}

func newLoginAuth(c *Client, opts Options) (*loginAuth, error) {
	if opts.Username == "" || opts.Password == "" {
		return nil, errors.New("Username and Password must both be set")
	}
	a := &loginAuth{
		client:   c,
		username: opts.Username,
		password: opts.Password,
		remember: opts.RememberLogin,
		captcha:  opts.Captcha,
		now:      time.Now,
		lock:     make(chan struct{}, 1),
	}
	if opts.TOTPSecret != "" {
		var err error
		if a.totpKey, err = parseTOTPSecret(opts.TOTPSecret); err != nil {
			return nil, err
		}
	}
	return a, nil
}

func (a *loginAuth) acquire(ctx context.Context) error {
	select {
	case a.lock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for the login: %w", ctx.Err())
	}
}

func (a *loginAuth) release() { <-a.lock }

func (a *loginAuth) authorize(ctx context.Context, req *http.Request, _ []byte) error {
	token, err := a.current(ctx)
	if err != nil {
		return err
	}
	setToken(req, token)
	return nil
}

// current returns a valid token, after a login if needed.
func (a *loginAuth) current(ctx context.Context) (string, error) {
	if err := a.acquire(ctx); err != nil {
		return "", err
	}
	defer a.release()

	now := a.now()
	if a.token != "" && now.Before(a.expires) {
		return a.token, nil
	}
	if now.Before(a.failedUntil) {
		return "", a.failure
	}
	token, lifetime, err := a.login(ctx)
	if err != nil {
		err = fmt.Errorf("login: %w", err)
		pause := loginCooldown
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			pause = max(pause, apiErr.RetryAfter)
		} else if ctx.Err() != nil {
			return "", err // this caller gave up, which says nothing about the next
		}
		a.failure, a.failedUntil = err, a.now().Add(pause)
		return "", err
	}
	a.token, a.issued = token, now
	a.expires = now.Add(lifetime - min(time.Minute, lifetime/10))
	return token, nil
}

func (a *loginAuth) rejected(ctx context.Context, req *http.Request) bool {
	if a.acquire(ctx) != nil {
		return false
	}
	defer a.release()
	if req.Header.Get("Authorization") != "Token "+a.token {
		return true // another call has already replaced it
	}
	if a.now().Sub(a.issued) < minTokenAge {
		return false
	}
	a.token = ""
	return true
}

// waitForNewCode waits until the TOTP code differs from the last one sent, because
// a code works only once.
func (a *loginAuth) waitForNewCode(ctx context.Context) error {
	for a.totpKey != nil && a.now().Unix()/totpSeconds == a.codeStep {
		next := time.Unix((a.codeStep+1)*totpSeconds, 0)
		select {
		case <-time.After(next.Sub(a.now())):
		case <-ctx.Done():
			return fmt.Errorf("waiting for a new TOTP code: %w", ctx.Err())
		}
	}
	return nil
}

func (a *loginAuth) login(ctx context.Context) (token string, lifetime time.Duration, err error) {
	if err := a.waitForNewCode(ctx); err != nil {
		return "", 0, err
	}
	captcha := Captcha{Response: "api"}
	if a.captcha != nil {
		if captcha, err = a.captcha(ctx); err != nil {
			return "", 0, fmt.Errorf("captcha: %w", err)
		}
	}
	body := map[string]string{"username": a.username, "password": a.password, "captcha": captcha.Response}
	if captcha.Type != "" {
		body["captchaType"] = captcha.Type
	}
	if captcha.Key != "" {
		body["key"] = captcha.Key
	}
	lifetime = loginLifetime
	if a.remember {
		body["remember"] = "yes"
		lifetime = rememberLifetime
	}
	header := http.Header{}
	if a.totpKey != nil {
		now := a.now()
		a.codeStep = now.Unix() / totpSeconds
		header.Set("X-TOTP", totpCode(a.totpKey, now))
	}

	r := request{method: http.MethodPost, path: "/auth/login/", body: body, header: header, sensitive: true}
	data, err := a.client.do(ctx, r)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
		// Documented as "the username or password is invalid".
		return "", 0, fmt.Errorf("%w: %w", ErrUnauthorized, err)
	}
	if err != nil {
		return "", 0, err
	}
	var resp struct {
		Key       string `json:"key"`
		ExpiresIn int64  `json:"expiresIn"`
	}
	if err := r.unmarshal(data, &resp); err != nil {
		return "", 0, newDecodeError(r, nil, err)
	}
	if resp.Key == "" {
		return "", 0, errors.New("the response has no token")
	}
	if hasSpace(resp.Key) {
		return "", 0, fmt.Errorf("the token in the response %w", errSpace)
	}
	if resp.ExpiresIn > 0 {
		lifetime = min(time.Duration(resp.ExpiresIn), rememberLifetime/time.Second) * time.Second
	}
	return resp.Key, lifetime, nil
}
