package nobitex

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	defaultTimeout    = 10 * time.Second
	defaultMaxRetries = 2
	defaultBackoff    = 200 * time.Millisecond
	maxBackoff        = 5 * time.Second

	// maxRetryWait is the longest Retry-After that is waited for. The error is
	// returned at once if the server asks for more.
	maxRetryWait = 30 * time.Second

	maxResponseBytes = 32 << 20
)

//go:embed version
var versionFile string

// Version returns the version of this package, such as "0.3.0".
func Version() string { return strings.TrimSpace(versionFile) }

// Options configures a Client. The zero value is a client for public data.
//
// Private methods need one of three kinds of credentials: an API key, a token,
// or a username and password. NewClient rejects a mix of them.
//
// Credentials are hidden when Options are printed, logged or written as JSON. Go
// cannot do that for fmt and Options in an unexported field of your own struct.
// A struct that embeds Options inherits these methods, so its other fields are
// missing from the output. Use a named field instead.
type Options struct {
	// BaseURL defaults to DefaultBaseURL.
	BaseURL string

	// HTTPClient is used as given, except that redirects are never followed. It
	// is not modified. The default is a client with keep-alive tuned for many
	// requests to one host.
	HTTPClient *http.Client

	// Timeout limits each attempt, including reading the body. The default is 10
	// seconds. It is ignored if HTTPClient is set.
	Timeout time.Duration

	// UserAgent names your program, such as "MyBot-1.0". It is sent as
	// "TraderBot/MyBot-1.0", the form Nobitex asks for.
	UserAgent string

	// MaxRetries is how often a read is repeated after a network error, HTTP 429
	// or HTTP 5xx. 0 means 2, and a negative value turns retries off. Orders,
	// cancels and logins are never repeated.
	MaxRetries int

	// APIPublicKey and APIPrivateKey are the two parts of an API key, as shown
	// when the key is created. Requests are signed with them.
	APIPublicKey  string
	APIPrivateKey string

	// Token is an existing session token, sent as "Authorization: Token ...".
	Token string

	// Username and Password log in when a private method is first called, and
	// again when the token expires. After a failed login, private methods return
	// its error for 30 seconds before they try again.
	Username string
	Password string

	// TOTPSecret is the Base32 secret of the two-factor app. It is only needed
	// with Username and Password, and only if the account uses two-factor
	// authentication.
	TOTPSecret string

	// RememberLogin asks for a token with a long life, instead of a few hours.
	RememberLogin bool

	// Captcha is called for the answer to a captcha before each login. Nobitex
	// documents that logins need one. Without it, the login is sent with the
	// value "api", which Nobitex used to accept from programs. The function must
	// return when ctx ends.
	Captcha func(ctx context.Context) (Captcha, error)
}

// Client calls the Nobitex API. It is safe for concurrent use.
type Client struct {
	baseURL    string
	http       *http.Client
	userAgent  string
	maxRetries int
	backoff    time.Duration

	// auth returns nil without credentials. It is a function because fmt prints
	// what a struct or a pointer leads to, if a Client is in an unexported field.
	auth func() authenticator
}

// validBaseURL allows no "@", so that a valid URL never holds a password.
func validBaseURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && !strings.ContainsAny(s, "@?#")
}

// NewClient returns a client. It checks the options and sends no request.
func NewClient(opts Options) (*Client, error) {
	c := &Client{
		baseURL:    strings.TrimRight(opts.BaseURL, "/"),
		userAgent:  "TraderBot/go-nobitex-" + Version(),
		maxRetries: opts.MaxRetries,
		backoff:    defaultBackoff,
	}

	if c.baseURL == "" {
		c.baseURL = DefaultBaseURL
	}
	if !validBaseURL(c.baseURL) {
		return nil, errors.New("nobitex: BaseURL must be an http or https URL with a host and an optional path")
	}

	if strings.ContainsFunc(opts.UserAgent, unicode.IsControl) {
		return nil, errors.New("nobitex: UserAgent has a control character")
	}
	if opts.UserAgent != "" {
		c.userAgent = "TraderBot/" + strings.TrimPrefix(opts.UserAgent, "TraderBot/")
	}
	if c.maxRetries == 0 {
		c.maxRetries = defaultMaxRetries
	}

	if opts.Timeout < 0 {
		return nil, errors.New("nobitex: Timeout is negative")
	}
	if opts.HTTPClient != nil {
		copied := *opts.HTTPClient
		c.http = &copied
	} else {
		c.http = &http.Client{Timeout: opts.Timeout, Transport: newTransport()}
		if opts.Timeout == 0 {
			c.http.Timeout = defaultTimeout
		}
	}
	// A redirect could take credentials to another host, and net/http can turn a
	// redirected POST into a GET. The API does not use redirects.
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	auth, err := newAuthenticator(c, opts)
	c.auth = func() authenticator { return auth }
	if err != nil {
		return nil, fmt.Errorf("nobitex: %w", err)
	}
	return c, nil
}

func newTransport() http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	transport := base.Clone()
	transport.MaxIdleConnsPerHost = 32
	return transport
}

// request describes one API call.
type request struct {
	method string
	path   string // escaped, starts with "/"
	query  url.Values
	body   any // sent as JSON unless nil
	header http.Header

	private        bool // needs credentials
	retry          bool // set only for reads
	bulk           bool // changes many things, and can fail after some of them
	failsWithOrder bool // a documented refusal contains the order
	sensitive      bool // the response holds a secret and is kept out of errors
}

// changes reports whether r places, changes or cancels something.
func (r request) changes() bool { return r.private && !r.retry }

// unmarshal reads a response to r.
func (r request) unmarshal(body []byte, target any) error {
	err := json.Unmarshal(body, target)
	if err != nil && r.sensitive {
		return errors.New("unexpected format") // err can quote the response
	}
	return err
}

// fetch sends r and converts the response from its wire type W to T. op is the
// method name used in errors.
func fetch[W, T any](ctx context.Context, c *Client, op string, r request, convert func(W) (T, error)) (T, error) {
	var (
		wire   W
		result T
	)
	body, err := c.do(ctx, r)
	if err == nil {
		if err = r.unmarshal(body, &wire); err == nil {
			result, err = convert(wire)
		}
		if err == nil && r.changes() && !isOK(readStatus(body)) {
			err = errors.New("it has no status")
		}
		if apiErr, ok := err.(*APIError); ok { // a failure that only convert can see
			apiErr.StatusCode = http.StatusOK
			apiErr.Body = errorBody(body)
		} else if err != nil {
			err = newDecodeError(r, body, err)
		}
	}
	if err != nil {
		var zero T
		return zero, fmt.Errorf("nobitex: %s: %w", op, err)
	}
	return result, nil
}

// do sends r, repeats it if that is allowed, and returns the body of a
// successful response.
func (c *Client) do(ctx context.Context, r request) ([]byte, error) {
	if r.private && c.auth() == nil {
		return nil, ErrNoCredentials
	}
	target := c.baseURL + r.path
	if len(r.query) > 0 {
		target += "?" + r.query.Encode()
	}
	var payload []byte
	if r.body != nil {
		var err error
		if payload, err = json.Marshal(r.body); err != nil {
			return nil, fmt.Errorf("encoding the request: %w", err)
		}
	}

	renewed := false
	for attempt := 0; ; {
		req, err := c.newRequest(ctx, r, target, payload)
		if err != nil {
			return nil, err
		}
		body, retryable, err := c.send(req, r)
		if err == nil {
			return body, nil
		}

		if r.private && errors.Is(err, ErrUnauthorized) {
			// A token can end early. Read again once if a new login can help.
			if c.auth().rejected(ctx, req) && r.retry && !renewed {
				renewed = true
				continue
			}
			return nil, err
		}
		if !r.retry || !retryable || attempt >= c.maxRetries || ctx.Err() != nil {
			return nil, err
		}
		if err := c.wait(ctx, attempt, err); err != nil {
			return nil, err
		}
		attempt++
	}
}

// wait pauses before the next attempt after cause. It returns an error if there
// should be no next attempt.
func (c *Client) wait(ctx context.Context, attempt int, cause error) error {
	delay := maxBackoff
	if attempt < 10 {
		delay = min(c.backoff<<attempt, maxBackoff)
	}
	delay = rand.N(delay + 1)

	var apiErr *APIError
	if errors.As(cause, &apiErr) && apiErr.RetryAfter > 0 {
		if apiErr.RetryAfter > maxRetryWait {
			return cause
		}
		delay = max(delay, apiErr.RetryAfter)
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < delay {
		return cause
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w; last attempt: %w", ctx.Err(), cause)
	}
}

func (c *Client) newRequest(ctx context.Context, r request, target string, payload []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, r.method, target, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("creating the request: invalid URL")
	}
	for key, values := range r.header {
		req.Header[key] = values
	}
	req.Header.Set("User-Agent", c.userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.private {
		if err := c.auth().authorize(ctx, req, payload); err != nil {
			return nil, err
		}
	}
	return req, nil
}

// send makes one attempt.
func (c *Client) send(req *http.Request, r request) (body []byte, retryable bool, err error) {
	if err := req.Context().Err(); err != nil {
		return nil, false, fmt.Errorf("the request was not sent: %w", err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err // without the URL and its query
		}
		err = fmt.Errorf("sending the request: %w", err)
		if r.changes() {
			err = lostError{err}
		}
		return nil, true, err
	}
	defer func() { _ = resp.Body.Close() }()

	var buf bytes.Buffer
	if n := resp.ContentLength; n > 0 && n <= maxResponseBytes {
		buf.Grow(int(n) + bytes.MinRead)
	}
	_, readErr := buf.ReadFrom(io.LimitReader(resp.Body, maxResponseBytes+1))
	body = buf.Bytes()

	if resp.StatusCode/100 != 2 {
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return nil, retryable, failure(r, resp, body)
	}
	if readErr != nil {
		return nil, true, newDecodeError(r, body, readErr)
	}
	if len(body) > maxResponseBytes {
		return nil, false, newDecodeError(r, body, errTooLarge)
	}
	if isFailure(body) {
		return nil, false, failure(r, resp, body)
	}
	return body, false, nil
}
