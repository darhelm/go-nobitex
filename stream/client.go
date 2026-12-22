package stream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/centrifugal/centrifuge-go"

	nobitex "github.com/darhelm/go-nobitex"
)

// WebSocket addresses.
const (
	DefaultURL = "wss://ws.nobitex.ir/connection/websocket"
	TestnetURL = "wss://testnetws.nobitex.ir/connection/websocket"
)

const (
	handshakeTimeout = 10 * time.Second
	replyTimeout     = 5 * time.Second
	writeTimeout     = 5 * time.Second

	// refreshRetry is a bit longer than the time after which the library repeats a
	// token refresh that the server refused, 10 seconds or 15 after a timeout.
	refreshRetry = 20 * time.Second
)

var (
	// ErrClosed is returned by calls on a closed Client.
	ErrClosed = errors.New("nobitex: stream client is closed")

	// ErrMessagesLost is in a ChannelError after a reconnection, if messages sent
	// in the meantime could not be recovered, or if the server cannot tell.
	ErrMessagesLost = errors.New("messages were lost during a reconnection")
)

// Options configures a Client. The zero value is ready for public channels.
type Options struct {
	// URL defaults to DefaultURL.
	URL string

	// API is a client with credentials. It is needed for SubscribeMyOrders and
	// SubscribeMyTrades only, and gets the tokens for the connection.
	API *nobitex.Client

	// DialContext opens the TCP connection. If it is set, the proxy settings of
	// the environment are not used.
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)

	// OnConnect is called after every successful connection, including the first.
	OnConnect func()

	// OnDisconnect is called when an established connection is lost, but not after
	// Close.
	OnDisconnect func(*DisconnectError)

	// OnError receives failed reconnection attempts and token refreshes, and a
	// *ChannelError for a rejected subscription, an unreadable message or lost
	// messages. If the server refuses a subscription only for the moment, the
	// client tries again without a report.
	OnError func(error)
}

// Format implements fmt.Formatter. It hides all credentials.
func (o Options) Format(f fmt.State, verb rune) {
	type plain Options // without this method
	if strings.ContainsAny(o.URL, "@?#") {
		o.URL = "[hidden]" // New rejects it, but it can hold a password
	}
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, verb), plain(o))
}

// LogValue implements slog.LogValuer. It hides all credentials.
func (o Options) LogValue() slog.Value { return slog.StringValue(fmt.Sprintf("%+v", o)) }

// DisconnectError tells why a connection ended.
type DisconnectError struct {
	Code   uint32 // the close code of the server if it is 3000 or more
	Reason string
	Final  bool // the client has closed itself and will not reconnect
}

func (e *DisconnectError) Error() string {
	return fmt.Sprintf("nobitex: stream disconnected: %s (code %d)", e.Reason, e.Code)
}

// ChannelError reports a problem with one channel.
type ChannelError struct {
	Channel string
	Code    uint32 // the error code of the server, or 0
	Data    []byte // the message, if it could not be read
	Final   bool   // the subscription has ended
	Err     error
}

func (e *ChannelError) Error() string {
	return fmt.Sprintf("nobitex: channel %s: %v", e.Channel, e.Err)
}

// Unwrap returns the underlying error.
func (e *ChannelError) Unwrap() error { return e.Err }

// Client is one WebSocket connection. It is safe for concurrent use.
type Client struct {
	opts   Options
	conn   *centrifuge.Client
	ctx    context.Context // ends when the client is closed
	cancel context.CancelFunc

	started   atomic.Bool // Connect was called
	connected atomic.Bool // was ever connected
	ready     chan error  // the outcome of the first connection attempt

	connectErr string // why the first attempt failed, only used by onLog

	callbacks   sync.Mutex // held while a function of the user runs
	subscribing sync.Mutex // see Close

	mu        sync.Mutex
	sockets   map[*socket]struct{} // open TCP connections
	refreshed time.Time            // when the token of a live connection was last replaced
}

// Format implements fmt.Formatter. It shows the server address only.
func (c *Client) Format(f fmt.State, _ rune) { _, _ = fmt.Fprintf(f, "stream.Client{%s}", c.opts.URL) }

// LogValue implements slog.LogValuer. It shows the server address only.
func (c *Client) LogValue() slog.Value { return slog.StringValue(fmt.Sprint(c)) }

// New returns a Client. It does not connect.
func New(opts Options) (*Client, error) {
	if opts.URL == "" {
		opts.URL = DefaultURL
	}
	u, err := url.Parse(opts.URL)
	// The library reads a comma as a list of addresses.
	if err != nil || u.Scheme != "wss" && u.Scheme != "ws" || u.Host == "" || u.User != nil ||
		strings.ContainsAny(opts.URL, "?#,") {
		return nil, errors.New("nobitex: the stream URL must be a ws or wss URL without user, query and fragment")
	}

	c := &Client{opts: opts, ready: make(chan error, 1), sockets: map[*socket]struct{}{}}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	config := centrifuge.Config{
		Name:             "go-nobitex",
		Header:           http.Header{"User-Agent": {"TraderBot/go-nobitex-" + nobitex.Version()}},
		NetDialContext:   c.dial,
		ReadTimeout:      replyTimeout,
		WriteTimeout:     writeTimeout,
		HandshakeTimeout: handshakeTimeout,

		// The log is used instead of OnError, because with OnError the library
		// (v0.12.1) locks up when a token refresh fails with a temporary error.
		// The OnError of a subscription has the same fault.
		LogLevel:   centrifuge.LogLevelDebug,
		LogHandler: c.onLog,
	}
	if opts.DialContext != nil {
		config.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	}
	if opts.API != nil {
		config.GetToken = func(centrifuge.ConnectionTokenEvent) (string, error) { return c.token() }
	}
	c.conn = centrifuge.NewJsonClient(opts.URL, config)
	c.conn.OnConnected(func(centrifuge.ConnectedEvent) { c.onConnected() })
	c.conn.OnConnecting(func(e centrifuge.ConnectingEvent) {
		if c.connected.Load() { // otherwise this is the first attempt
			c.onDisconnected(&DisconnectError{Code: e.Code, Reason: e.Reason})
		}
	})
	c.conn.OnDisconnected(func(e centrifuge.DisconnectedEvent) {
		c.onDisconnected(&DisconnectError{Code: e.Code, Reason: e.Reason, Final: true})
	})
	return c, nil
}

// Connect opens the connection and waits until it is ready. If the first attempt
// fails or ctx ends, it closes the Client and returns the error. Later the Client
// reconnects by itself, whatever happens to ctx. Connect can be called once.
func (c *Client) Connect(ctx context.Context) error {
	if c.closed() {
		return ErrClosed
	}
	if c.started.Swap(true) {
		return errors.New("nobitex: Connect was already called")
	}
	go func() {
		if err := c.conn.Connect(); err != nil {
			c.fail(err)
		}
	}()

	var err error
	select {
	case err = <-c.ready:
	case <-ctx.Done():
		err = ctx.Err()
	case <-c.ctx.Done():
		return ErrClosed
	}
	if err != nil {
		c.Close()
		return fmt.Errorf("nobitex: connecting to the stream: %w", err)
	}
	return nil
}

// Close ends the connection and all subscriptions. No handler starts after Close
// returns, but one that is already running may still finish. Close can be called
// more than once.
func (c *Client) Close() {
	c.mu.Lock()
	first := !c.closed()
	c.cancel()
	c.mu.Unlock()
	if !first {
		return
	}
	disconnected := make(chan struct{})
	go func() {
		// The library (v0.12.1) reads its connection without a lock when it
		// subscribes, so this must not happen at the same time. The same race
		// remains when a connection drops while the library subscribes or answers a
		// ping. It does no harm: the write fails, and the client reconnects.
		c.subscribing.Lock()
		_ = c.conn.Disconnect() // says goodbye to the server
		c.subscribing.Unlock()
		close(disconnected)
		c.closeSockets()

		// conn.Close waits for a running handler while it holds a lock that
		// Unsubscribe needs, so wait here until the handler ends. No other starts.
		c.callbacks.Lock()
		c.callbacks.Unlock()
		c.conn.Close()
	}()
	select {
	case <-disconnected:
	case <-time.After(time.Second):
		c.closeSockets()
	}
}

func (c *Client) closed() bool { return c.ctx.Err() != nil }

// call runs a function of the user, unless the client is closed.
func (c *Client) call(fn func()) {
	c.callbacks.Lock()
	defer c.callbacks.Unlock()
	if !c.closed() {
		fn()
	}
}

// fail ends the first connection attempt.
func (c *Client) fail(err error) {
	select {
	case c.ready <- err:
	default: // it has already ended
	}
}

func (c *Client) onConnected() {
	if !c.connected.Swap(true) {
		c.fail(nil)
	}
	if c.opts.OnConnect != nil {
		c.call(c.opts.OnConnect)
	}
}

func (c *Client) onDisconnected(err *DisconnectError) {
	if !c.connected.Load() {
		c.fail(err)
		return
	}
	c.call(func() {
		if err.Final {
			c.Close()
		}
		if c.opts.OnDisconnect != nil {
			c.opts.OnDisconnect(err)
		}
	})
}

func (c *Client) onError(err error) {
	if c.opts.OnError != nil {
		c.call(func() { c.opts.OnError(err) })
	}
}

func (c *Client) onLog(e centrifuge.LogEntry) {
	switch e.Message {
	case "error creating new transport", "error sending connect frame", "connect error":
		if c.connected.Load() {
			c.onError(fmt.Errorf("nobitex: reconnecting to the stream: %s", e.Fields["error"]))
		} else if e.Message == "connect error" { // conn.Connect returns the others
			c.connectErr = e.Fields["error"]
		}
	case "reconnect with delay":
		// The library tries again after a temporary error, but Connect should not.
		// After other errors it calls OnDisconnected.
		if !c.connected.Load() && c.connectErr != "" {
			c.fail(errors.New(c.connectErr))
		}
	}
}

func (c *Client) setRefreshed(t time.Time) (last time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	last, c.refreshed = c.refreshed, t
	return last
}

// token is called by the library before connecting, and before a token expires.
func (c *Client) token() (string, error) {
	if c.conn.State() == centrifuge.StateConnected {
		// The library does not tell when the server refuses a new token for the
		// moment. It only asks for another one soon. Tokens are valid for 20 minutes.
		if time.Since(c.setRefreshed(time.Now())) < refreshRetry {
			c.onError(errors.New("nobitex: the server did not accept the new stream token, trying again"))
		}
	}
	token, err := c.opts.API.WebSocketToken(c.ctx)
	if err == nil {
		return token, nil
	}
	c.setRefreshed(time.Time{}) // this failure is reported below
	if !c.connected.Load() {
		c.fail(err)
		return "", err
	}
	c.onError(err)
	if c.conn.State() != centrifuge.StateConnected {
		c.closeSockets() // the library forgets the connection it has just opened
	}
	var apiErr *nobitex.APIError
	if errors.Is(err, nobitex.ErrUnauthorized) || errors.Is(err, nobitex.ErrNoCredentials) ||
		errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
		// Do not repeat this: Nobitex blocks addresses that send bad credentials.
		return "", centrifuge.ErrUnauthorized
	}
	return "", err
}

// socket is a TCP connection that Close can find. Without it, a connection that
// is still being set up would outlive the Client.
type socket struct {
	net.Conn
	client *Client
}

func (s *socket) Close() error {
	s.client.mu.Lock()
	delete(s.client.sockets, s)
	s.client.mu.Unlock()
	return s.Conn.Close()
}

func (c *Client) closeSockets() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for s := range c.sockets {
		_ = s.Conn.Close()
	}
	clear(c.sockets)
}

func (c *Client) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(c.ctx, cancel)()

	open := c.opts.DialContext
	if open == nil {
		open = new(net.Dialer).DialContext
	}
	conn, err := open(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed() {
		_ = conn.Close()
		return nil, ErrClosed
	}
	s := &socket{conn, c}
	c.sockets[s] = struct{}{}
	return s, nil
}
