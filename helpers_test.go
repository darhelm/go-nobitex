package nobitex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain makes every transport cloned from http.DefaultTransport refuse to
// leave this machine, so no default test can reach an exchange.
func TestMain(m *testing.M) {
	http.DefaultTransport.(*http.Transport).DialContext = dialLoopback
	os.Exit(m.Run())
}

var errNotLoopback = errors.New("tests must not leave this machine")

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func dialLoopback(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !isLoopback(host) {
		return nil, fmt.Errorf("%w: %s", errNotLoopback, addr)
	}
	return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, network, addr)
}

// guard is a transport that refuses and reports every non-loopback request.
type guard struct {
	report func(format string, args ...any)
}

func (g guard) RoundTrip(req *http.Request) (*http.Response, error) {
	if !isLoopback(req.URL.Hostname()) {
		g.report("test tried to reach %s", req.URL.Host)
		return nil, errNotLoopback
	}
	return http.DefaultTransport.RoundTrip(req)
}

// newTestClient is how tests build clients. It adds the guard.
func newTestClient(t testing.TB, opts Options) *Client {
	t.Helper()
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Transport: guard{t.Errorf}, Timeout: 5 * time.Second}
	}
	c, err := NewClient(opts)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c.backoff = time.Millisecond
	return c
}

// sent is a request as the server saw it.
type sent struct {
	Method, Target, Body string
	Header               http.Header
	uri                  string // Target with the path of the recorder
}

// recorder answers requests below its own URL and keeps them. All recorders share
// one server, so that the tests do not use up the ports of the machine.
type recorder struct {
	URL  string
	mu   sync.Mutex
	reqs []sent
}

var shared struct {
	sync.Mutex
	server   *httptest.Server
	handlers map[string]http.Handler // by the first element of the path
}

func serveShared(w http.ResponseWriter, r *http.Request) {
	name, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	shared.Lock()
	handler := shared.handlers[name]
	shared.Unlock()
	if handler == nil {
		handler = http.NotFoundHandler()
	}
	handler.ServeHTTP(w, r)
}

func newRecorder(t testing.TB, handler func(w http.ResponseWriter, r *http.Request, n int)) *recorder {
	t.Helper()
	shared.Lock()
	defer shared.Unlock()
	if shared.server == nil {
		shared.handlers = map[string]http.Handler{}
		shared.server = httptest.NewServer(http.HandlerFunc(serveShared)) // runs until the test binary ends
	}
	name := fmt.Sprintf("server-%d", len(shared.handlers)+1)
	prefix := "/" + name
	rec := &recorder{URL: shared.server.URL + prefix}
	shared.handlers[name] = http.StripPrefix(prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, sent{r.Method, strings.TrimPrefix(r.RequestURI, prefix), string(body), r.Header.Clone(), r.RequestURI})
		n := len(rec.reqs)
		rec.mu.Unlock()
		handler(w, r, n)
	}))
	return rec
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}

func (r *recorder) last(t testing.TB) sent {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reqs) == 0 {
		t.Fatal("no request was sent")
	}
	return r.reqs[len(r.reqs)-1]
}

// replies answers every request with status and body.
func replies(t testing.TB, status int, body string) *recorder {
	t.Helper()
	return newRecorder(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}

func fixture(t testing.TB, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (s sent) check(t testing.TB, method, target, body string) {
	t.Helper()
	if s.Method != method || s.Target != target || s.Body != body {
		t.Errorf("sent %s %s %s\nwant %s %s %s", s.Method, s.Target, s.Body, method, target, body)
	}
	if got, want := s.Header.Get("Content-Type"), map[bool]string{true: "application/json"}[body != ""]; got != want {
		t.Errorf("Content-Type = %q, want %q", got, want)
	}
}

func wantAPIError(t testing.TB, err error, status int, code string) *APIError {
	t.Helper()
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v (%T), want an *APIError", err, err)
	}
	if apiErr.StatusCode != status || apiErr.Code != code {
		t.Errorf("got status %d code %q, want %d %q", apiErr.StatusCode, apiErr.Code, status, code)
	}
	return apiErr
}

func servePrivate(t *testing.T, body string) (*Client, *recorder) {
	t.Helper()
	srv := replies(t, 200, body)
	return newTestClient(t, Options{BaseURL: srv.URL, APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey}), srv
}
