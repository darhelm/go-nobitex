package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	nobitex "github.com/darhelm/go-nobitex"
)

var errNotLoopback = errors.New("tests must not leave this machine")

func dialLoopback(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("%w: %s", errNotLoopback, addr)
	}
	return new(net.Dialer).DialContext(ctx, network, addr)
}

// command is a command of the Centrifugo protocol, as the client sends it.
type command struct {
	ID        int                           `json:"id"`
	Connect   *struct{ Token, Name string } `json:"connect"`
	Subscribe *struct {
		Channel string
		Recover bool
		Epoch   string
		Offset  int
	} `json:"subscribe"`
	Unsubscribe *struct{ Channel string } `json:"unsubscribe"`
	Refresh     *struct{ Token string }   `json:"refresh"`
}

// server speaks the protocol as the Nobitex server does. The replies are the
// ones recorded there.
type server struct {
	*httptest.Server
	t testing.TB

	// Hooks return a reply without its id, "" for the usual reply, or hangUp.
	onConnect   func(n int, token string) string
	onSubscribe func(channel string) string
	onRefresh   func(token string) string

	mu       sync.Mutex
	conns    []*serverConn
	header   http.Header
	commands []command
	events   chan string // "connect", "subscribe <channel>", "pong", ...
}

const hangUp = "hang up" // the server closes the connection instead of answering

type serverConn struct {
	*websocket.Conn
	mu sync.Mutex
}

func (c *serverConn) send(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.WriteMessage(websocket.TextMessage, []byte(text))
}

func newServer(t testing.TB) *server {
	s := &server{t: t, events: make(chan string, 10_000)}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(func() {
		s.mu.Lock()
		for _, c := range s.conns {
			_ = c.Close()
		}
		s.mu.Unlock()
		s.Close()
	})
	return s
}

func (s *server) url() string { return "ws" + strings.TrimPrefix(s.URL, "http") }

func (s *server) serve(w http.ResponseWriter, r *http.Request) {
	conn, err := new(websocket.Upgrader).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c := &serverConn{Conn: conn}
	s.mu.Lock()
	s.conns = append(s.conns, c)
	n := len(s.conns)
	s.header = r.Header
	s.mu.Unlock()
	defer func() { _ = conn.Close() }()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsCloseError(err, websocket.CloseNormalClosure) {
				s.events <- "goodbye"
			}
			return
		}
		for line := range strings.Lines(string(data)) {
			if strings.TrimSpace(line) == "{}" {
				s.events <- "pong"
				continue
			}
			var cmd command
			if err := json.Unmarshal([]byte(line), &cmd); err != nil {
				s.t.Errorf("client sent %q: %v", line, err)
				return
			}
			s.mu.Lock()
			s.commands = append(s.commands, cmd)
			s.mu.Unlock()
			s.answer(c, n, cmd)
		}
	}
}

func (s *server) answer(c *serverConn, n int, cmd command) {
	reply, event := "", ""
	hook := func(f string, usual string) {
		if reply = f; reply == "" {
			reply = usual
		}
	}
	switch {
	case cmd.Connect != nil:
		event = "connect"
		custom := ""
		if s.onConnect != nil {
			custom = s.onConnect(n, cmd.Connect.Token)
		}
		hook(custom, `"connect":{"client":"c","version":"6.9.3 OSS","ping":25,"pong":true}`)
	case cmd.Subscribe != nil:
		event = "subscribe " + cmd.Subscribe.Channel
		custom := ""
		if s.onSubscribe != nil {
			custom = s.onSubscribe(cmd.Subscribe.Channel)
		}
		hook(custom, `"subscribe":{"recoverable":true,"epoch":"bjInjyMm","offset":100,"positioned":true}`)
	case cmd.Unsubscribe != nil:
		event = "unsubscribe " + cmd.Unsubscribe.Channel
		reply = `"unsubscribe":{}`
	case cmd.Refresh != nil:
		event = "refresh " + cmd.Refresh.Token
		custom := ""
		if s.onRefresh != nil {
			custom = s.onRefresh(cmd.Refresh.Token)
		}
		hook(custom, `"refresh":{"client":"c","version":"6.9.3 OSS","expires":true,"ttl":1200}`)
	}
	if reply == hangUp {
		_ = c.Close()
	} else {
		c.send(fmt.Sprintf(`{"id":%d,%s}`, cmd.ID, reply))
	}
	s.events <- event
}

// last returns the newest connection.
func (s *server) last() *serverConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[len(s.conns)-1]
}

func push(channel, data string, offset int) string {
	return fmt.Sprintf(`{"push":{"channel":%q,"pub":{"data":%s,"offset":%d}}}`, channel, data, offset)
}

// expect waits for an event and skips others.
func (s *server) expect(event string) {
	s.t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case got := <-s.events:
			if got == event {
				return
			}
		case <-timeout:
			s.t.Fatalf("the client did not send %q", event)
		}
	}
}

// expectAll waits for events in any order.
func (s *server) expectAll(events ...string) {
	s.t.Helper()
	timeout := time.After(5 * time.Second)
	for len(events) > 0 {
		select {
		case got := <-s.events:
			events = slices.DeleteFunc(events, func(e string) bool { return e == got })
		case <-timeout:
			s.t.Fatalf("the client did not send %q", events)
		}
	}
}

// receive waits for a value.
func receive[T any](t testing.TB, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		var zero T
		t.Fatalf("timed out waiting for a %T", zero)
		return zero
	}
}

func newTestClient(t testing.TB, opts Options) *Client {
	t.Helper()
	if opts.DialContext == nil {
		opts.DialContext = dialLoopback
	}
	c, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func connect(t testing.TB, c *Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
}

// newAPI returns a REST client whose server hands out token-1, token-2, ...
// tokenStatus can turn that into an error.
func newAPI(t testing.TB, tokenStatus func(n int) int) *nobitex.Client {
	t.Helper()
	var (
		mu sync.Mutex
		n  int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Token secret":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/auth/ws/token/":
			mu.Lock()
			n++
			number := n
			mu.Unlock()
			if tokenStatus != nil {
				if status := tokenStatus(number); status != 200 {
					w.WriteHeader(status)
					return
				}
			}
			_, _ = fmt.Fprintf(w, `{"status":"ok","token":"token-%d"}`, number)
		case r.URL.Path == "/users/profile":
			_, _ = io.WriteString(w, `{"status":"ok","profile":{"websocketAuthParam":"1987577c"}}`)
		}
	}))
	t.Cleanup(srv.Close)
	api, err := nobitex.NewClient(nobitex.Options{BaseURL: srv.URL, Token: "secret", MaxRetries: -1})
	if err != nil {
		t.Fatal(err)
	}
	return api
}
