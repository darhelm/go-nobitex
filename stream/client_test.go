package stream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	nobitex "github.com/darhelm/go-nobitex"
)

func TestTestsCannotReachTheExchange(t *testing.T) {
	c := newTestClient(t, Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err == nil || !strings.Contains(err.Error(), errNotLoopback.Error()) || !strings.Contains(err.Error(), "ws.nobitex.ir:443") {
		t.Errorf("err = %v", err)
	}
}

func TestNewRejectsBadURLs(t *testing.T) {
	for _, bad := range []string{"https://ws.nobitex.ir", "ws.nobitex.ir", "wss://", "wss://a,wss://b", "wss://a/?token=x", "wss://a/#b", "wss://u:hunter2@a", "wss://a/%zz", "wss://a?", "wss://a#", "wss://a/?"} {
		if _, err := New(Options{URL: bad}); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: err = %v", bad, err)
		}
	}
}

func TestPublicConnection(t *testing.T) {
	s := newServer(t)
	connected := make(chan bool, 1)
	c := newTestClient(t, Options{URL: s.url(), OnConnect: func() { connected <- true }})
	connect(t, c)
	receive(t, connected)
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := s.header.Get("User-Agent"); got != "TraderBot/go-nobitex-"+nobitex.Version() {
		t.Errorf("User-Agent = %q", got)
	}
	if s.commands[0].Connect.Token != "" {
		t.Error("a public connection sent a token")
	}
}

func TestPingIsAnswered(t *testing.T) {
	s := newServer(t)
	c := newTestClient(t, Options{URL: s.url()})
	connect(t, c)
	for range 4 {
		s.last().send("{}")
		s.expect("pong")
	}
}

func TestReconnect(t *testing.T) {
	s := newServer(t)
	connects := make(chan bool, 10)
	lost := make(chan *DisconnectError, 10)
	c := newTestClient(t, Options{
		URL:          s.url(),
		OnConnect:    func() { connects <- true },
		OnDisconnect: func(e *DisconnectError) { lost <- e },
	})
	out := make(chan any, 10)
	sub, err := channelTests[0].subscribe(c, out)
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	receive(t, connects)
	s.expect("subscribe " + sub.Channel())
	s.last().send(push(sub.Channel(), bookData, 101))
	receive(t, out)

	// The close frame that the server sends to a client that does not answer pings.
	_ = s.last().WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(3012, "no pong"), time.Now().Add(time.Second))
	if e := receive(t, lost); e.Code != 3012 || e.Reason != "no pong" || e.Final {
		t.Errorf("got %+v", e)
	}
	receive(t, connects)
	s.expect("subscribe " + sub.Channel())
	s.last().send(push(sub.Channel(), bookData, 102))
	receive(t, out)

	// It asked for the messages after the last one it got.
	s.mu.Lock()
	defer s.mu.Unlock()
	last := s.commands[len(s.commands)-1].Subscribe
	if last == nil || !last.Recover || last.Offset != 101 || last.Epoch != "bjInjyMm" {
		t.Errorf("subscribed again with %+v", last)
	}
}

func TestReconnectAfterBrokenConnection(t *testing.T) {
	s := newServer(t)
	lost := make(chan *DisconnectError, 10)
	c := newTestClient(t, Options{URL: s.url(), OnDisconnect: func(e *DisconnectError) { lost <- e }})
	connect(t, c)
	s.expect("connect")
	_ = s.last().NetConn().Close()
	if e := receive(t, lost); e.Final {
		t.Errorf("got %+v", e)
	}
	s.expect("connect")
}

func TestFinalDisconnect(t *testing.T) {
	s := newServer(t)
	lost := make(chan *DisconnectError, 10)
	c := newTestClient(t, Options{URL: s.url(), OnDisconnect: func(e *DisconnectError) { lost <- e }})
	connect(t, c)
	_ = s.last().WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(3501, "bad request"), time.Now().Add(time.Second))
	if e := receive(t, lost); e.Code != 3501 || !e.Final || !strings.Contains(e.Error(), "bad request") {
		t.Errorf("got %+v", e)
	}
	if _, err := channelTests[0].subscribe(c, nil); !errors.Is(err, ErrClosed) {
		t.Errorf("err = %v, want ErrClosed", err)
	}
}

func TestFailedReconnectsAreReported(t *testing.T) {
	s := newServer(t)
	failures := make(chan error, 100)
	var refuse atomic.Bool
	c := newTestClient(t, Options{
		URL:     s.url(),
		OnError: func(err error) { failures <- err },
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if refuse.Load() {
				return nil, errors.New("no route")
			}
			return dialLoopback(ctx, network, addr)
		},
	})
	connect(t, c)
	refuse.Store(true)
	_ = s.last().Close()
	if err := receive(t, failures); !strings.Contains(err.Error(), "no route") {
		t.Errorf("err = %v", err)
	}
	s.expect("connect")
	refuse.Store(false)
	s.expect("connect")
}

func TestConnectFailures(t *testing.T) {
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }))
	defer busy.Close()
	for name, tt := range map[string]struct {
		opts Options
		want string
	}{
		"refused by HTTP": {Options{URL: "ws" + strings.TrimPrefix(busy.URL, "http")}, "bad handshake"},
		"dial error": {Options{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("no route")
		}}, "no route"},
	} {
		c := newTestClient(t, tt.opts)
		err := c.Connect(t.Context())
		if err == nil || !strings.HasPrefix(err.Error(), "nobitex: ") || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v", name, err)
		}
		if err := c.Connect(t.Context()); !errors.Is(err, ErrClosed) {
			t.Errorf("%s: a second Connect gave %v, want ErrClosed", name, err)
		}
	}
}

func TestFirstAttemptIsNotRepeated(t *testing.T) {
	for reply, want := range map[string]uint32{
		`"error":{"code":100,"message":"internal server error","temporary":true}`: 0,
		`"error":{"code":103,"message":"permission denied"}`:                      103,
	} {
		s := newServer(t)
		s.onConnect = func(int, string) string { return reply }
		c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { t.Errorf("OnError: %v", err) }})
		done := make(chan error, 1)
		go func() { done <- c.Connect(context.Background()) }()
		err := receive(t, done)
		var lost *DisconnectError
		if err == nil || errors.As(err, &lost) != (want != 0) || want != 0 && lost.Code != want || want == 0 && !strings.Contains(err.Error(), "internal server error") {
			t.Errorf("%s: err = %v", reply, err)
		}
		if _, err := c.SubscribeTrades("BTCIRT", func(nobitex.Trade) {}); !errors.Is(err, ErrClosed) {
			t.Errorf("%s: the client is still open: %v", reply, err)
		}
	}
}

// The client learns about failed attempts from the log of the library, by the
// exact texts. TestFailedReconnectsAreReported covers the third one, and
// TestFirstAttemptIsNotRepeated a fourth.
func TestFailedReconnectsAreFoundInTheLog(t *testing.T) {
	t.Run("connect error", func(t *testing.T) {
		s := newServer(t)
		s.onConnect = func(n int, _ string) string {
			if n == 2 {
				return `"error":{"code":100,"message":"internal server error","temporary":true}`
			}
			return ""
		}
		failures := make(chan error, 10)
		c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { failures <- err }})
		connect(t, c)
		_ = s.last().Close()
		if err := receive(t, failures); !strings.Contains(err.Error(), "internal server error") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("error sending connect frame", func(t *testing.T) {
		s := newServer(t)
		var broken atomic.Bool
		failures := make(chan error, 10)
		c := newTestClient(t, Options{
			URL:     s.url(),
			OnError: func(err error) { failures <- err },
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := dialLoopback(ctx, network, addr)
				return &testConn{Conn: conn, onClose: func() {}, broken: &broken}, err
			},
		})
		connect(t, c)
		broken.Store(true)
		_ = s.last().Close()
		if err := receive(t, failures); !strings.Contains(err.Error(), "reconnecting to the stream: EOF") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestCloseDuringTheHandshake(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0") // accepts and never answers
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	c := newTestClient(t, Options{URL: "ws://" + silent.Addr().String()})
	done := make(chan error, 1)
	go func() { done <- c.Connect(context.Background()) }()
	conn, err := silent.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	start := time.Now()
	c.Close()
	if err := receive(t, done); !errors.Is(err, ErrClosed) || time.Since(start) > 2*time.Second {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
}

func TestConnectHonoursTheContext(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0") // accepts and never answers
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	c := newTestClient(t, Options{URL: "ws://" + silent.Addr().String()})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := c.Connect(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
}

func TestConnectTwice(t *testing.T) {
	c := newTestClient(t, Options{URL: newServer(t).url()})
	connect(t, c)
	if err := c.Connect(t.Context()); err == nil || errors.Is(err, ErrClosed) {
		t.Errorf("err = %v", err)
	}
}

func TestTokenIsSentAndRefreshed(t *testing.T) {
	s := newServer(t)
	s.onConnect = func(int, string) string {
		return `"connect":{"client":"c","version":"6.9.3 OSS","expires":true,"ttl":1,"ping":25,"pong":true}`
	}
	c := newTestClient(t, Options{URL: s.url(), API: newAPI(t, nil)})
	connect(t, c)
	s.expect("refresh token-2")
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := s.commands[0].Connect.Token; got != "token-1" {
		t.Errorf("connected with %q", got)
	}
}

func TestExpiredTokenIsReplacedOnReconnect(t *testing.T) {
	s := newServer(t)
	s.onConnect = func(n int, token string) string {
		if n > 1 && token == "token-1" {
			return `"error":{"code":109,"message":"token expired"}`
		}
		return ""
	}
	connects := make(chan bool, 10)
	c := newTestClient(t, Options{URL: s.url(), API: newAPI(t, nil), OnConnect: func() { connects <- true }})
	connect(t, c)
	receive(t, connects)
	_ = s.last().Close()
	receive(t, connects)
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := s.commands[len(s.commands)-1].Connect.Token; got != "token-2" {
		t.Errorf("connected with %q", got)
	}
}

func TestTemporaryRefreshErrorDoesNotBlock(t *testing.T) {
	// centrifuge-go v0.12.1 locks up here if its OnError is used.
	s := newServer(t)
	s.onConnect = func(int, string) string {
		return `"connect":{"client":"c","version":"6.9.3 OSS","expires":true,"ttl":1,"ping":25,"pong":true}`
	}
	s.onRefresh = func(string) string { return `"error":{"code":100,"message":"internal server error","temporary":true}` }
	c := newTestClient(t, Options{URL: s.url(), API: newAPI(t, nil), OnError: func(error) {}})
	out := make(chan any, 1)
	sub, err := channelTests[0].subscribe(c, out)
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("refresh token-2")
	s.last().send(push(sub.Channel(), bookData, 101))
	receive(t, out)
	s.last().send("{}")
	s.expect("pong")
}

func TestTokenErrors(t *testing.T) {
	t.Run("first token", func(t *testing.T) {
		s := newServer(t)
		c := newTestClient(t, Options{URL: s.url(), API: newAPI(t, func(int) int { return 401 })})
		if err := c.Connect(t.Context()); !errors.Is(err, nobitex.ErrUnauthorized) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("no credentials", func(t *testing.T) {
		api, _ := nobitex.NewClient(nobitex.Options{})
		c := newTestClient(t, Options{URL: newServer(t).url(), API: api})
		if err := c.Connect(t.Context()); !errors.Is(err, nobitex.ErrNoCredentials) {
			t.Errorf("err = %v", err)
		}
	})
	setup := func(t *testing.T, status int) (*server, chan error, chan *DisconnectError) {
		s := newServer(t)
		s.onConnect = func(n int, token string) string {
			if n > 1 && token == "token-1" {
				return `"error":{"code":109,"message":"token expired"}`
			}
			return ""
		}
		failures, lost := make(chan error, 10), make(chan *DisconnectError, 10)
		c := newTestClient(t, Options{
			URL:          s.url(),
			OnError:      func(err error) { failures <- err },
			OnDisconnect: func(e *DisconnectError) { lost <- e },
			API: newAPI(t, func(n int) int {
				if n == 2 {
					return status
				}
				return 200
			}),
		})
		connect(t, c)
		s.expect("connect")
		_ = s.last().Close()
		receive(t, lost)
		return s, failures, lost
	}
	waitFor := func(t *testing.T, failures chan error, target error) {
		t.Helper()
		for !errors.Is(receive(t, failures), target) {
		}
	}
	t.Run("a temporary failure is tried again", func(t *testing.T) {
		s, failures, _ := setup(t, 429)
		waitFor(t, failures, nobitex.ErrRateLimited)
		s.expect("connect") // refused, expired token
		s.expect("connect")
	})
	for _, status := range []int{401, 403} {
		t.Run(fmt.Sprintf("HTTP %d is final", status), func(t *testing.T) {
			_, failures, lost := setup(t, status)
			var apiErr *nobitex.APIError
			for !errors.As(receive(t, failures), &apiErr) {
			}
			if e := receive(t, lost); apiErr.StatusCode != status || !e.Final {
				t.Errorf("got %+v and %+v", apiErr, e)
			}
		})
	}
}

func TestRefusedRefreshIsReported(t *testing.T) {
	failures := make(chan error, 10)
	s := newServer(t)
	c := newTestClient(t, Options{URL: s.url(), API: newAPI(t, nil), OnError: func(err error) { failures <- err }})
	connect(t, c)
	// The library asks for a token when the old one ends, and again 10 seconds
	// later only if the server refused the new one.
	for want := range 2 {
		if _, err := c.token(); err != nil || len(failures) != want {
			t.Errorf("call %d: err = %v, %d reports", want+1, err, len(failures))
		}
	}
	if err := receive(t, failures); !strings.Contains(err.Error(), "did not accept") {
		t.Errorf("err = %v", err)
	}
	c.setRefreshed(time.Now().Add(-20 * time.Minute))
	if _, err := c.token(); err != nil || len(failures) != 0 {
		t.Errorf("a normal refresh: err = %v, %d reports", err, len(failures))
	}
}

func TestFailedTokenRequestClosesItsConnection(t *testing.T) {
	s := newServer(t)
	s.onConnect = func(n int, token string) string {
		if n > 1 && token == "token-1" {
			return `"error":{"code":109,"message":"token expired"}`
		}
		return ""
	}
	var open atomic.Int32
	connects := make(chan bool, 10)
	c := newTestClient(t, Options{
		URL:       s.url(),
		OnConnect: func() { connects <- true },
		API: newAPI(t, func(n int) int {
			if n == 2 {
				return 429
			}
			return 200
		}),
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dialLoopback(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			open.Add(1)
			return &testConn{Conn: conn, onClose: sync.OnceFunc(func() { open.Add(-1) })}, nil
		},
	})
	connect(t, c)
	receive(t, connects)
	_ = s.last().Close()
	receive(t, connects)
	if n := open.Load(); n != 1 {
		t.Errorf("%d open connections, want 1", n)
	}
}

// testConn can fail writes and tells when it is closed.
type testConn struct {
	net.Conn
	onClose func()
	broken  *atomic.Bool // fail writes after the first answer of the server
	read    atomic.Bool
}

func (c *testConn) Close() error { c.onClose(); return c.Conn.Close() }

func (c *testConn) Read(p []byte) (int, error) { c.read.Store(true); return c.Conn.Read(p) }

func (c *testConn) Write(p []byte) (int, error) {
	if c.broken != nil && c.broken.Load() && c.read.Load() {
		return 0, errors.New("broken pipe")
	}
	return c.Conn.Write(p)
}

func TestFormattingHidesCredentials(t *testing.T) {
	api, err := nobitex.NewClient(nobitex.Options{Token: "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{URL: "wss://u:s3cret@example.com", API: api}
	c := newTestClient(t, Options{API: api})
	sub, err := c.SubscribeTrades("BTCIRT", func(nobitex.Trade) {})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []any{opts, &opts, c, sub} {
		var out bytes.Buffer
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%d"} {
			fmt.Fprintf(&out, format+"\n", v)
		}
		slog.New(slog.NewTextHandler(&out, nil)).Info("m", "v", v)
		slog.New(slog.NewJSONHandler(&out, nil)).Info("m", "v", v)
		if strings.Contains(out.String(), "s3cret") {
			t.Errorf("%T: %s", v, out.String())
		}
	}
	if got := fmt.Sprintf("%+v", c); got != "stream.Client{wss://ws.nobitex.ir/connection/websocket}" {
		t.Errorf("got %s", got)
	}
}

func TestHandlersRunInOrderAndOneAtATime(t *testing.T) {
	s := newServer(t)
	var running atomic.Int32
	var got []string
	done := make(chan bool)
	const n = 500
	handler := func(trade nobitex.Trade) {
		if running.Add(1) != 1 {
			t.Error("two handlers ran at the same time")
		}
		got = append(got, trade.Amount)
		running.Add(-1)
		if len(got) == 2*n {
			close(done)
		}
	}
	c := newTestClient(t, Options{URL: s.url()})
	for _, symbol := range []string{"BTCIRT", "BTCUSDT"} {
		if _, err := c.SubscribeTrades(symbol, handler); err != nil {
			t.Fatal(err)
		}
	}
	connect(t, c)
	s.expectAll("subscribe public:trades-BTCIRT", "subscribe public:trades-BTCUSDT")
	want := make([]string, 0, 2*n)
	for i := range n {
		trade := func(k int) string { return fmt.Sprintf(`{"price":"1","time":1,"type":"buy","volume":"%d"}`, k) }
		s.last().send(push("public:trades-BTCIRT", trade(2*i), i+1) + "\n" + push("public:trades-BTCUSDT", trade(2*i+1), i+1))
		want = append(want, fmt.Sprint(2*i), fmt.Sprint(2*i+1))
	}
	receive(t, done)
	if !slices.Equal(got, want) {
		t.Error("messages were handled out of order")
	}
}

func TestCloseInsideHandler(t *testing.T) {
	s := newServer(t)
	c := newTestClient(t, Options{URL: s.url()})
	closed := make(chan bool, 1)
	sub, err := c.SubscribeOrderBook("BTCUSDT", func(nobitex.OrderBook) { c.Close(); closed <- true })
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	s.last().send(push(sub.Channel(), bookData, 101))
	receive(t, closed)
	s.expect("closed")
}

func TestUnsubscribeWhileClosing(t *testing.T) {
	// The library locks up in both cases if it is closed before the callback ends.
	t.Run("after a final disconnect", func(t *testing.T) {
		s := newServer(t)
		var sub *Subscription
		left := make(chan bool, 1)
		c := newTestClient(t, Options{URL: s.url(), OnDisconnect: func(*DisconnectError) {
			time.Sleep(20 * time.Millisecond) // lets Close go on
			sub.Unsubscribe()
			left <- true
		}})
		sub, err := c.SubscribeOrderBook("BTCUSDT", func(nobitex.OrderBook) {})
		if err != nil {
			t.Fatal(err)
		}
		connect(t, c)
		s.expect("subscribe " + sub.Channel())
		_ = s.last().WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(3501, "bad request"), time.Now().Add(time.Second))
		receive(t, left)
	})
	t.Run("after Close in the same callback", func(t *testing.T) {
		s := newServer(t)
		s.onSubscribe = func(channel string) string {
			if strings.Contains(channel, "BTCIRT") {
				return `"error":{"code":103,"message":"permission denied"}`
			}
			return ""
		}
		var c *Client
		var other *Subscription
		left := make(chan bool, 1)
		c = newTestClient(t, Options{URL: s.url(), OnError: func(error) {
			c.Close()
			time.Sleep(20 * time.Millisecond)
			other.Unsubscribe()
			left <- true
		}})
		for _, symbol := range []string{"BTCIRT", "BTCUSDT"} {
			var err error
			if other, err = c.SubscribeOrderBook(symbol, func(nobitex.OrderBook) {}); err != nil {
				t.Fatal(err)
			}
		}
		connect(t, c)
		receive(t, left)
	})
}

func TestSubscribeWhileClosing(t *testing.T) {
	s := newServer(t)
	for i := range 20 {
		started, left := make(chan bool), make(chan error, 1)
		var c *Client
		c = newTestClient(t, Options{URL: s.url(), OnConnect: func() {
			close(started)
			_, err := c.SubscribeTrades("BTCIRT", func(nobitex.Trade) {})
			if err == nil {
				_, err = c.SubscribeTrades("USDTIRT", func(nobitex.Trade) {})
			}
			left <- err
		}})
		connect(t, c)
		var wg sync.WaitGroup
		for j := range 4 {
			wg.Go(func() { _, _ = c.SubscribeTrades(fmt.Sprintf("C%dIRT", j), func(nobitex.Trade) {}) })
		}
		wg.Go(func() { <-started; c.Close() })
		wg.Wait()
		if err := receive(t, left); err != nil && !errors.Is(err, ErrClosed) {
			t.Errorf("round %d: err = %v", i, err)
		}
		if _, err := c.SubscribeTrades("ETHIRT", func(nobitex.Trade) {}); !errors.Is(err, ErrClosed) {
			t.Errorf("round %d: after Close: err = %v", i, err)
		}
	}
}

func TestCloseDuringTraffic(t *testing.T) {
	s := newServer(t)
	c := newTestClient(t, Options{URL: s.url(), OnDisconnect: func(e *DisconnectError) { t.Errorf("OnDisconnect after Close: %v", e) }})
	var closed atomic.Bool
	seen := make(chan bool, 100_000)
	sub, err := c.SubscribeOrderBook("BTCUSDT", func(nobitex.OrderBook) {
		if closed.Load() {
			t.Error("a handler started after Close")
		}
		seen <- true
	})
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 1; ; i++ {
			select {
			case <-stop:
				return
			default:
				s.last().send(push(sub.Channel(), bookData, i))
			}
		}
	})
	receive(t, seen)
	var closers sync.WaitGroup
	for range 5 {
		closers.Go(c.Close)
	}
	closers.Wait()
	time.Sleep(5 * time.Millisecond) // a handler that was already running may finish
	closed.Store(true)
	time.Sleep(20 * time.Millisecond)
	close(stop)
	wg.Wait()
}

func TestNoGoroutineLeak(t *testing.T) {
	s := newServer(t)
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	before := runtime.NumGoroutine()
	for range 10 {
		c, _ := New(Options{URL: s.url(), DialContext: dialLoopback})
		_, _ = c.SubscribeOrderBook("BTCUSDT", func(nobitex.OrderBook) {})
		connect(t, c)
		c.Close()

		c, _ = New(Options{URL: "ws://" + silent.Addr().String(), DialContext: dialLoopback})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
		_ = c.Connect(ctx)
		cancel()

		c, _ = New(Options{}) // never connected
		c.Close()
	}
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before+2 {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			t.Fatalf("%d goroutines, %d before\n%s", runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestConcurrentUse(t *testing.T) {
	s := newServer(t)
	c := newTestClient(t, Options{URL: s.url()})
	connect(t, c)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			sub, err := c.SubscribeTrades(fmt.Sprintf("COIN%dIRT", i), func(nobitex.Trade) {})
			if err != nil {
				t.Error(err)
				return
			}
			sub.Unsubscribe()
		})
	}
	wg.Wait()
	s.last().send("{}")
	s.expect("pong")
}

func TestErrorTexts(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want string
	}{
		{&DisconnectError{Code: 3012, Reason: "no pong"}, "nobitex: stream disconnected: no pong (code 3012)"},
		{&ChannelError{Channel: "public:x", Err: errors.New("boom")}, "nobitex: channel public:x: boom"},
	} {
		if tt.err.Error() != tt.want {
			t.Errorf("got %q, want %q", tt.err, tt.want)
		}
	}
}
