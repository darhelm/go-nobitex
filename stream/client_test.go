package stream

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge-go"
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
	for _, bad := range []string{"https://ws.nobitex.ir", "WSS://ws.nobitex.ir", "ws.nobitex.ir", "wss://", "wss://a,wss://b", "wss://a/?token=x", "wss://a/#b", "wss://u:hunter2@a", "wss://a/%zz", "wss://a?", "wss://a#", "wss://a/?"} {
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

func TestDisconnectWithoutACodeIsReported(t *testing.T) {
	for name, end := range map[string]func(*serverConn){
		"push with code 0":    func(c *serverConn) { c.send(`{"push":{"disconnect":{"code":0,"reason":"bye"}}}`) },
		"push without a code": func(c *serverConn) { c.send(`{"push":{"disconnect":{"reason":"bye"}}}`) },
		"close frame": func(c *serverConn) {
			_ = c.WriteControl(websocket.CloseMessage, nil, time.Now().Add(time.Second))
		},
	} {
		s := newServer(t)
		events := make(chan string, 10)
		c := newTestClient(t, Options{
			URL:       s.url(),
			OnConnect: func() { events <- "connect" },
			OnDisconnect: func(e *DisconnectError) {
				if e.Final || e.Reason == "" {
					t.Errorf("%s: got %+v", name, e)
				}
				events <- "disconnect"
			},
		})
		connect(t, c)
		s.expect("connect")
		end(s.last())
		for _, want := range []string{"connect", "disconnect", "connect"} {
			if got := receive(t, events); got != want {
				t.Errorf("%s: got %q, want %q", name, got, want)
			}
		}
	}
}

func TestFinalDisconnect(t *testing.T) {
	s := newServer(t)
	lost := make(chan *DisconnectError, 10)
	c := newTestClient(t, Options{URL: s.url(), OnDisconnect: func(e *DisconnectError) { lost <- e }})
	connect(t, c)
	start := time.Now()
	_ = s.last().WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(3501, "bad request"), start.Add(time.Second))
	if e := receive(t, lost); time.Since(start) > 700*time.Millisecond || e.Code != 3501 || !e.Final || !strings.Contains(e.Error(), "bad request") {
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
	for range 2 {
		if err := receive(t, failures); !strings.Contains(err.Error(), "no route") {
			t.Errorf("err = %v", err)
		}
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

func TestDialErrorsKeepTheirType(t *testing.T) {
	own := &net.OpError{Op: "dial", Err: errors.New("no route")}
	s := newServer(t)
	failures := make(chan error, 10)
	var dials atomic.Int32
	c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { failures <- err }, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dials.Add(1) > 1 {
			return nil, own
		}
		return dialLoopback(ctx, network, addr)
	}})
	connect(t, c)
	_ = s.last().NetConn().Close()
	if err := receive(t, failures); !errors.Is(err, own) || strings.Count(err.Error(), "no route") != 1 {
		t.Errorf("err = %v", err)
	}

	c = newTestClient(t, Options{URL: s.url(), DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, own }})
	if err := c.Connect(t.Context()); !errors.Is(err, own) || strings.Count(err.Error(), "no route") != 1 {
		t.Errorf("err = %v", err)
	}
}

func TestFirstAttemptIsNotRepeated(t *testing.T) {
	for reply, want := range map[string]uint32{
		`"error":{"code":100,"message":"internal server error","temporary":true}`: 0,
		`"error":{"code":109,"message":"internal server error: token expired"}`:   0,
		`"error":{"code":103,"message":"permission denied"}`:                      103,
	} {
		s := newServer(t)
		s.onConnect = func(int, string) string { return reply }
		c := newTestClient(t, Options{URL: s.url(), API: newAPI(t, nil), OnError: func(err error) { t.Errorf("OnError: %v", err) }})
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

func TestConnectionThatEndsBeforeItIsReady(t *testing.T) {
	t.Run("first attempt", func(t *testing.T) {
		s := newServer(t)
		s.onConnect = func(int, string) string { return hangUp }
		var dials atomic.Int32
		c := newTestClient(t, Options{URL: s.url(), DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dials.Add(1)
			return dialLoopback(ctx, network, addr)
		}})
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		if err := c.Connect(ctx); err == nil || !strings.Contains(err.Error(), "the server closed the connection") {
			t.Errorf("err = %v", err)
		}
		time.Sleep(20 * time.Millisecond)
		if n := dials.Load(); n != 1 {
			t.Errorf("%d connections, want 1", n)
		}
	})
	t.Run("reconnect", func(t *testing.T) {
		s := newServer(t)
		s.onConnect = func(n int, _ string) string {
			if n == 2 || n == 3 {
				return hangUp
			}
			return ""
		}
		failures, connects := make(chan error, 10), make(chan bool, 10)
		c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { failures <- err }, OnConnect: func() { connects <- true }})
		connect(t, c)
		receive(t, connects)
		_ = s.last().Close()
		receive(t, connects)
		if len(failures) != 2 {
			t.Fatalf("%d reports, want 2", len(failures))
		}
		if err := <-failures; !strings.Contains(err.Error(), "the server closed the connection") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestRefusedReconnectIsReportedOnce(t *testing.T) {
	s := newServer(t)
	s.onConnect = func(n int, _ string) string {
		if n == 2 {
			return `"error":{"code":103,"message":"permission denied"}`
		}
		return ""
	}
	lost := make(chan *DisconnectError, 10)
	c := newTestClient(t, Options{URL: s.url(),
		OnError:      func(err error) { t.Errorf("OnError: %v", err) },
		OnDisconnect: func(e *DisconnectError) { lost <- e },
	})
	connect(t, c)
	_ = s.last().Close()
	receive(t, lost)
	if e := receive(t, lost); !e.Final || e.Code != 103 || e.Reason != "permission denied" {
		t.Errorf("got %+v", e)
	}
}

func TestFailedReconnects(t *testing.T) {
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
		var refusal *centrifuge.Error
		if err := receive(t, failures); !errors.As(err, &refusal) || refusal.Code != 100 || err.Error() != "nobitex: reconnecting to the stream: "+refusal.Error() {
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
		if err := receive(t, failures); !strings.Contains(err.Error(), "reconnecting to the stream: client disconnected") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestOwnDialerIgnoresTheProxy(t *testing.T) {
	// The proxy variables are read once per process, so this needs a new one.
	if os.Getenv("HTTP_PROXY") != "http://proxy.invalid:3128" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestOwnDialerIgnoresTheProxy$", "-test.v")
		cmd.Env = append(os.Environ(), "HTTP_PROXY=http://proxy.invalid:3128", "NO_PROXY=")
		if out, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("--- PASS")) {
			t.Errorf("%v\n%s", err, out)
		}
		return
	}
	var dialed string
	c := newTestClient(t, Options{URL: "ws://stream.invalid", DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = addr
		return nil, errors.New("no route")
	}})
	if err := c.Connect(t.Context()); err == nil || dialed != "stream.invalid:80" {
		t.Errorf("dialed %q, err = %v", dialed, err)
	}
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
	// The TCP connection ends as well.
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Errorf("the connection is still open: %v", err)
	}
}

func TestCloseEndsASilentHandshakeAtOnce(t *testing.T) {
	const upgrade = "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n"
	for name, tt := range map[string]struct {
		scheme    string
		upgrade   bool
		reconnect bool
	}{
		"WebSocket":          {"ws", false, false},
		"TLS":                {"wss", false, false},
		"connect command":    {"ws", true, false},
		"while reconnecting": {"ws", false, true},
	} {
		silent, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = silent.Close() }()
		target, s := silent.Addr().String(), newServer(t)
		var dials atomic.Int32
		c := newTestClient(t, Options{URL: tt.scheme + "://example.com", DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			if dials.Add(1) == 1 && tt.reconnect {
				return dialLoopback(ctx, network, s.Listener.Addr().String())
			}
			return dialLoopback(ctx, network, target)
		}})
		if tt.reconnect {
			connect(t, c)
			_ = s.last().NetConn().Close()
		} else {
			go func() { _ = c.Connect(context.Background()) }()
		}
		conn, err := silent.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		// Wait until the client waits for an answer.
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		in := bufio.NewReader(conn)
		if _, err := in.Peek(1); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if tt.upgrade {
			req, err := http.ReadRequest(in)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			_, _ = fmt.Fprintf(conn, upgrade, base64.StdEncoding.EncodeToString(sum[:]))
			if _, err := in.Peek(1); err != nil { // the connect command
				t.Fatal(err)
			}
		}
		start := time.Now()
		c.Close()
		if _, err := io.Copy(io.Discard, in); err != nil && !errors.Is(err, syscall.ECONNRESET) {
			t.Errorf("%s: the connection is still open: %v", name, err)
		}
		if d := time.Since(start); d > 700*time.Millisecond {
			t.Errorf("%s: closing the connection took %v", name, d)
		}
	}
}

func TestCloseEndsWhatIsStillRunning(t *testing.T) {
	ended := make(chan bool, 1)
	wait := func(ctx context.Context) error { <-ctx.Done(); ended <- true; return ctx.Err() }
	dialing := make(chan bool, 1)
	requested := make(chan bool, 1)
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		requested <- true
		_ = wait(r.Context())
	}))
	defer slow.Close()
	api, err := nobitex.NewClient(nobitex.Options{BaseURL: slow.URL, Token: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		opts    Options
		started chan bool
	}{
		"dial": {Options{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dialing <- true
			return nil, wait(ctx)
		}}, dialing},
		"token": {Options{API: api}, requested},
	} {
		c := newTestClient(t, tt.opts)
		done := make(chan error, 1)
		go func() { done <- c.Connect(context.Background()) }()
		receive(t, tt.started)
		c.Close()
		receive(t, ended)
		if err := receive(t, done); !errors.Is(err, ErrClosed) {
			t.Errorf("%s: err = %v, want ErrClosed", name, err)
		}
	}
}

func TestCloseWithABlockedConnection(t *testing.T) {
	s := newServer(t)
	var broken atomic.Bool
	closed := make(chan struct{})
	c := newTestClient(t, Options{URL: s.url(), DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dialLoopback(ctx, network, addr)
		return &testConn{Conn: conn, onClose: sync.OnceFunc(func() { close(closed) }), broken: &broken, blocks: closed}, err
	}})
	connect(t, c)
	broken.Store(true) // from now on, writes do not return before the connection is closed
	start := time.Now()
	c.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close took %v", d)
	}
	receive(t, closed)
}

func TestClosedConnectionsAreForgotten(t *testing.T) {
	freed := make(chan bool, 1)
	c := newTestClient(t, Options{DialContext: func(context.Context, string, string) (net.Conn, error) {
		conn, other := net.Pipe()
		_ = other.Close()
		big := &testConn{Conn: conn, onClose: func() {}}
		runtime.AddCleanup(big, func(freed chan bool) { freed <- true }, freed)
		return big, nil
	}})
	conn, err := c.dial(t.Context(), "tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	conn = nil
	for range 100 {
		runtime.GC()
		if len(freed) == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	runtime.KeepAlive(c)
	t.Error("the client keeps a closed connection")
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

func TestRefusedRefreshIsReported(t *testing.T) {
	s := newServer(t)
	s.onConnect = func(int, string) string {
		return `"connect":{"client":"c","version":"6.9.3 OSS","expires":true,"ttl":1,"ping":25,"pong":true}`
	}
	s.onRefresh = func(string) string { return `"error":{"code":100,"message":"internal server error","temporary":true}` }
	failures := make(chan error, 10)
	c := newTestClient(t, Options{URL: s.url(), API: newAPI(t, nil), OnError: func(err error) { failures <- err }})
	out := make(chan any, 1)
	sub, err := channelTests[0].subscribe(c, out)
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("refresh token-2")
	var refusal *centrifuge.Error
	if err := receive(t, failures); !errors.As(err, &refusal) || refusal.Code != 100 || err.Error() != "nobitex: refreshing the stream token: "+refusal.Error() {
		t.Errorf("err = %v", err)
	}
	s.last().send(push(sub.Channel(), bookData, 101))
	receive(t, out)
	s.last().send("{}")
	s.expect("pong")
	if len(failures) != 0 {
		t.Errorf("reported twice: %v", <-failures)
	}
}

func TestErrorsWaitForTheHandler(t *testing.T) {
	s := newServer(t)
	s.onConnect = func(int, string) string {
		return `"connect":{"client":"c","version":"6.9.3 OSS","expires":true,"ttl":1,"ping":25,"pong":true}`
	}
	running := false // not guarded, for the race detector
	started, failures := make(chan bool), make(chan error, 1)
	refused := make(chan bool, 1)
	c := newTestClient(t, Options{URL: s.url(),
		API: newAPI(t, func(n int) int {
			if n == 1 {
				return 200
			}
			refused <- true
			return 401
		}),
		OnError: func(err error) {
			if running {
				t.Error("OnError ran while a message was handled")
			}
			failures <- err
		},
	})
	sub, err := c.SubscribeOrderBook("BTCUSDT", func(nobitex.OrderBook) {
		running = true
		close(started)
		<-refused
		time.Sleep(20 * time.Millisecond)
		running = false
	})
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	s.last().send(push(sub.Channel(), bookData, 101))
	receive(t, started)
	if err := receive(t, failures); !errors.Is(err, nobitex.ErrUnauthorized) || !strings.HasPrefix(err.Error(), "nobitex: refreshing the stream token: ") {
		t.Errorf("err = %v", err)
	}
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
	broken  *atomic.Bool  // fail writes after the first answer of the server
	blocks  chan struct{} // if set, writes wait for this before they fail
	slow    *atomic.Bool  // delay writes
	read    atomic.Bool
}

func (c *testConn) Close() error { c.onClose(); return c.Conn.Close() }

func (c *testConn) Read(p []byte) (int, error) { c.read.Store(true); return c.Conn.Read(p) }

func (c *testConn) Write(p []byte) (int, error) {
	if c.broken != nil && c.broken.Load() && c.read.Load() {
		if c.blocks != nil {
			<-c.blocks
		}
		return 0, errors.New("broken pipe")
	}
	if c.slow != nil && c.slow.Load() {
		time.Sleep(30 * time.Millisecond)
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
	type config struct {
		Options Options
		Pointer *Options
		Client  *Client
		client  *Client
	}
	for _, v := range []any{opts, &opts, c, sub, config{opts, &opts, c, c}} {
		var out bytes.Buffer
		if err := json.NewEncoder(&out).Encode(v); err != nil {
			t.Errorf("%T: %v", v, err)
		}
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%d"} {
			fmt.Fprintf(&out, format+"\n", v)
		}
		slog.New(slog.NewTextHandler(&out, nil)).Info("m", "v", v)
		slog.New(slog.NewJSONHandler(&out, nil)).Info("m", "v", v)
		if strings.Contains(out.String(), "s3cret") {
			t.Errorf("%T: %s", v, out.String())
		}
	}
	opts.URL = TestnetURL
	if data, err := json.Marshal(opts); err != nil || string(data) != `{"URL":"`+TestnetURL+`"}` {
		t.Errorf("got %s, %v", data, err)
	}
	if got := fmt.Sprintf("%+v", c); got != "stream.Client{wss://ws.nobitex.ir/connection/websocket}" {
		t.Errorf("got %s", got)
	}
}

func TestFormattingHidesBadURLs(t *testing.T) {
	for _, bad := range []string{"wss://s3cret@a", "wss://s3cret:x@a", "u:s3cret@a", "u:s3cret@a:443/x", "s3cret@a", "//u:s3cret@a", "wss:/u:s3cret@a",
		"wss://u:s3cret%40a", "wss://a/#s3cret", "wss://a?token=s3cret", "wss://a,wss://u:s3cret@b", "://u:s3cret", "wss://u:s3cret", "https://a/s3cret"} {
		opts := Options{URL: bad}
		if _, err := New(opts); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: err = %v", bad, err)
		}
		data, err := json.Marshal(opts)
		if err != nil {
			t.Error(err)
		}
		out := bytes.NewBuffer(data)
		fmt.Fprintf(out, "%v %+v %#v %s %q", opts, opts, opts, &opts, opts)
		slog.New(slog.NewJSONHandler(out, nil)).Info("m", "v", opts)
		if strings.Contains(out.String(), "s3cret") {
			t.Errorf("%s: %s", bad, out)
		}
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
	closed := make(chan time.Duration, 1)
	sub, err := c.SubscribeOrderBook("BTCUSDT", func(nobitex.OrderBook) {
		start := time.Now()
		c.Close()
		closed <- time.Since(start)
	})
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	s.last().send(push(sub.Channel(), bookData, 101))
	if d := receive(t, closed); d > 500*time.Millisecond {
		t.Errorf("Close took %v", d)
	}
	s.expect("goodbye")
}

func TestCloseDoesNotWaitForAHandler(t *testing.T) {
	s := newServer(t)
	var slow atomic.Bool
	c := newTestClient(t, Options{URL: s.url(), DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dialLoopback(ctx, network, addr)
		return &testConn{Conn: conn, onClose: func() {}, slow: &slow}, err
	}})
	started, finish := make(chan bool), make(chan bool)
	defer close(finish)
	sub, err := c.SubscribeOrderBook("BTCUSDT", func(nobitex.OrderBook) { close(started); <-finish })
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	s.last().send(push(sub.Channel(), bookData, 101))
	receive(t, started)
	slow.Store(true) // Close waits for the goodbye, but not for the handler
	start := time.Now()
	c.Close()
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Errorf("Close took %v", d)
	}
	s.expect("goodbye")
}

func TestSubscribeOnAClosedClient(t *testing.T) {
	closing := newTestClient(t, Options{})
	closing.closed.Store(true) // the library follows a moment later
	ended := newTestClient(t, Options{})
	ended.conn.Close() // Close was called after the first check
	for name, c := range map[string]*Client{"closing": closing, "ended": ended} {
		if sub, err := c.SubscribeTrades("BTCIRT", func(nobitex.Trade) {}); sub != nil || !errors.Is(err, ErrClosed) {
			t.Errorf("%s: got %v, %v", name, sub, err)
		}
	}
}

func TestHandshakeTimeout(t *testing.T) {
	var left time.Duration
	c := newTestClient(t, Options{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		deadline, _ := ctx.Deadline()
		left = time.Until(deadline)
		return nil, errors.New("no route")
	}})
	if err := c.Connect(t.Context()); err == nil || left < 9*time.Second || left > 10*time.Second {
		t.Errorf("err = %v with a limit of %v", err, left)
	}
}

func TestNothingIsReportedAfterClose(t *testing.T) {
	c := newTestClient(t, Options{
		OnConnect:    func() { t.Error("OnConnect") },
		OnDisconnect: func(*DisconnectError) { t.Error("OnDisconnect") },
		OnError:      func(error) { t.Error("OnError") },
	})
	c.connected.Store(true)
	c.Close()
	// As if the events had been waiting.
	c.onConnected()
	c.onDisconnected(&DisconnectError{})
	c.onError(centrifuge.TransportError{Err: errors.New("no route")})
	c.report(call{}, &ChannelError{})
	time.Sleep(10 * time.Millisecond)

	// Connect must not take such an error for its own.
	c = newTestClient(t, Options{})
	c.Close()
	c.onError(centrifuge.TransportError{Err: errors.New("canceled")})
	c.onDisconnected(&DisconnectError{})
	c.onConnected()
	if len(c.ready) != 0 {
		t.Errorf("Connect would return %v", <-c.ready)
	}
}

func TestUnsubscribeWhileClosing(t *testing.T) {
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

// streamGoroutines counts the goroutines of clients, and not those of test servers.
// It leaves out those that wait for a reply, because they end after 5 seconds.
func streamGoroutines() (n int) {
	buf := make([]byte, 4<<20)
	for stack := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(stack, "(*queue).work") || strings.Contains(stack, "centrifugal/centrifuge-go") && !strings.Contains(stack, "sendAsyncOn") {
			n++
		}
	}
	return n
}

func TestNoGoroutineLeak(t *testing.T) {
	s := newServer(t)
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	before := streamGoroutines()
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
	for streamGoroutines() > before {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines, %d before", streamGoroutines(), before)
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
