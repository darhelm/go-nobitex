package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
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

const handshakeTimeout = 10 * time.Second // the default of the library is 1 second

var (
	// ErrClosed is returned by calls on a closed Client.
	ErrClosed = errors.New("nobitex: stream client is closed")

	// ErrMessagesLost is in a ChannelError after a reconnection, if messages sent
	// in the meantime could not be recovered, or if the server cannot tell.
	ErrMessagesLost = errors.New("messages were lost during a reconnection")
)

// Options configures a Client. The zero value is ready for public channels.
//
// A struct that embeds Options inherits the methods that print, log and marshal
// them, so its other fields are missing from the output. Use a named field.
type Options struct {
	// URL defaults to DefaultURL.
	URL string

	// API is a client with credentials. It is needed for SubscribeMyOrders and
	// SubscribeMyTrades only, and gets the tokens for the connection. If it logs in
	// for that, the login and its Captcha function have five minutes.
	API *nobitex.Client

	// DialContext opens the TCP connection. If it is set, the proxy settings of
	// the environment are not used.
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)

	// OnConnect is called after every successful connection, including the first.
	OnConnect func()

	// OnDisconnect is called when an established connection is lost, but not after
	// Close. If Final is set, the client has given up: it is closed, and no more
	// data arrives.
	OnDisconnect func(*DisconnectError)

	// OnError receives failed reconnection attempts and token refreshes, and a
	// *ChannelError for a refused subscription, an unreadable message or lost
	// messages. Unless a ChannelError is Final, the client goes on by itself.
	// Before it gives up as a whole, it calls OnDisconnect with a Final error.
	OnError func(error)

	// OnSubscribe is called each time the server has confirmed a subscription,
	// also after a reconnection. Changes from then on arrive as messages, so this
	// is the time to load the current state over REST. If messages were lost,
	// OnError gets ErrMessagesLost first.
	OnSubscribe func(channel string)
}

// Format implements fmt.Formatter. It hides all credentials.
func (o Options) Format(f fmt.State, verb rune) {
	type plain Options // without this method
	o.URL = o.safeURL()
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, verb), plain(o))
}

func (o Options) safeURL() string {
	if o.URL != "" && !validURL(o.URL) {
		return "[hidden]" // it can hold a password
	}
	return o.URL
}

// validURL allows no "@", so that a valid URL never holds a password, no comma,
// which the library reads as a list of addresses, and no scheme with capital
// letters, on which it panics.
func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (strings.HasPrefix(s, "wss://") || strings.HasPrefix(s, "ws://")) && u.Host != "" && !strings.ContainsAny(s, "@?#,")
}

// MarshalJSON implements json.Marshaler. It writes the URL only.
func (o Options) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct{ URL string }{o.safeURL()})
}

// LogValue implements slog.LogValuer. It hides all credentials.
func (o Options) LogValue() slog.Value { return slog.StringValue(fmt.Sprintf("%+v", o)) }

// DisconnectError tells why a connection ended.
type DisconnectError struct {
	// Code is the close code of the server if it is 3000 or more, or its error
	// code if it refused the connection, such as 103 for "permission denied".
	// Numbers below 100 come from the library, such as 1 for a lost connection
	// and 2 for missing pings. They can change, so use Final to decide what to do
	// and Reason to tell why.
	Code   uint32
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
	queue  *queue
	ctx    context.Context // ends when Close has said goodbye to the server
	cancel context.CancelFunc

	started   atomic.Bool // Connect was called
	connected atomic.Bool // was ever connected
	closed    atomic.Bool
	dialed    atomic.Bool // the last connection attempt has no outcome yet
	dialErr   atomic.Pointer[error]
	ready     chan error // the outcome of the first connection attempt
}

// Format implements fmt.Formatter. It shows the server address only.
func (c *Client) Format(f fmt.State, _ rune) { _, _ = fmt.Fprintf(f, "stream.Client{%s}", c.opts.URL) }

// LogValue implements slog.LogValuer. It shows the server address only.
func (c *Client) LogValue() slog.Value { return slog.StringValue(fmt.Sprint(c)) }

// New returns a Client. It does not connect.
func New(opts Options) (*Client, error) {
	return newClient(opts, limits{token: 5 * time.Minute, messages: 10_000})
}

type limits struct {
	reply    time.Duration // for an answer of the server, 0 for that of the library
	token    time.Duration // for a token request, with the login and its captcha
	messages int           // that wait for the handlers
}

func newClient(opts Options, limits limits) (*Client, error) {
	if opts.URL == "" {
		opts.URL = DefaultURL
	}
	if !validURL(opts.URL) {
		return nil, errors.New("nobitex: the stream URL must be a ws or wss URL without user, query and fragment")
	}

	c := &Client{opts: opts, queue: newQueue(limits.messages), ready: make(chan error, 1)}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	config := centrifuge.Config{
		Name:             "go-nobitex",
		Header:           http.Header{"User-Agent": {"TraderBot/go-nobitex-" + nobitex.Version()}},
		NetDialContext:   c.dial,
		HandshakeTimeout: handshakeTimeout,
		ReadTimeout:      limits.reply,
	}
	if opts.DialContext != nil {
		config.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	}
	if opts.API != nil {
		config.GetToken = func(centrifuge.ConnectionTokenEvent) (string, error) {
			ctx, cancel := context.WithTimeout(c.ctx, limits.token)
			defer cancel()
			return opts.API.WebSocketToken(ctx)
		}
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
	c.conn.OnError(func(e centrifuge.ErrorEvent) { c.onError(e.Error) })
	return c, nil
}

// Connect opens the connection and waits until it is ready. If the first attempt
// fails or ctx ends, it closes the Client and returns the error. Later the Client
// reconnects by itself, whatever happens to ctx. Connect can be called once. It
// does not wait for OnConnect.
func (c *Client) Connect(ctx context.Context) error {
	if c.closed.Load() {
		return ErrClosed
	}
	if c.started.Swap(true) {
		return errors.New("nobitex: Connect was already called")
	}
	go func() { _ = c.conn.Connect() }() // errors reach onError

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
	c.queue.close()
	c.shut()
}

func (c *Client) shut() {
	c.closed.Store(true)
	disconnected := make(chan struct{})
	go func() {
		_ = c.conn.Disconnect() // says goodbye to the server
		close(disconnected)
		c.conn.Close() // waits for the callbacks of the library, one of which may be our caller
	}()
	select {
	case <-disconnected:
	case <-time.After(time.Second):
	}
	c.cancel()
}

// fail ends the first connection attempt.
func (c *Client) fail(err error) {
	select {
	case c.ready <- err:
	default: // it has already ended
	}
}

// The library calls the functions below, so they must not wait for the user.

func (c *Client) onConnected() {
	if c.closed.Load() {
		return
	}
	c.dialed.Store(false)
	if c.opts.OnConnect != nil {
		c.queue.push(call{run: c.opts.OnConnect})
	}
	if !c.connected.Swap(true) {
		c.fail(nil)
	}
}

func (c *Client) onDisconnected(err *DisconnectError) {
	if c.closed.Load() {
		return
	}
	if err.Reason == "" {
		err.Reason = "the server gave no reason"
	}
	if !c.connected.Load() {
		c.fail(err)
		return
	}
	if err.Final {
		c.shut()
	}
	c.queue.push(call{last: err.Final, run: func() {
		if c.opts.OnDisconnect != nil {
			c.opts.OnDisconnect(err)
		}
	}})
}

// onError gets the errors of connection attempts and token refreshes.
func (c *Client) onError(err error) {
	if c.closed.Load() || isFinal(err) { // onDisconnected follows a final error
		return
	}
	c.dialed.Store(false)
	action := "reconnecting to the stream"
	if errors.As(err, new(centrifuge.RefreshError)) {
		action = "refreshing the stream token"
	}
	err = errors.Unwrap(err) // the library adds a prefix of its own
	if dialErr := c.dialErr.Swap(nil); dialErr != nil && strings.Contains(err.Error(), (*dialErr).Error()) {
		err = *dialErr // the library keeps only the text
	}
	if !c.connected.Load() {
		c.fail(err)
		return
	}
	c.report(call{}, fmt.Errorf("nobitex: %s: %w", action, err))

	var apiErr *nobitex.APIError
	if errors.Is(err, nobitex.ErrUnauthorized) || errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
		// Do not repeat this: Nobitex blocks addresses that send bad credentials.
		c.onDisconnected(&DisconnectError{Code: 1, Reason: "unauthorized", Final: true})
	}
}

// report calls OnError with err. The other fields of next are kept.
func (c *Client) report(next call, err error) {
	if c.opts.OnError != nil {
		next.run = func() { c.opts.OnError(err) }
		c.queue.push(next)
	}
}

// isFinal reports whether err is a refusal of the server after which the library
// gives up. It then reports the same refusal as the reason of the end.
func isFinal(err error) bool {
	const tokenExpired = 109
	var refusal *centrifuge.Error
	return errors.As(err, &refusal) && !refusal.Temporary && refusal.Code != tokenExpired
}

// dial opens a TCP connection that ends with c.ctx, also if the server never
// answers on it.
func (c *Client) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if c.dialed.Swap(true) {
		// The library tries again without a report.
		err := centrifuge.ConnectError{Err: errors.New("the server closed the connection before it was ready")}
		c.onError(err)
		if !c.connected.Load() {
			return nil, err
		}
		c.dialed.Store(true)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(c.ctx, cancel)()

	open := c.opts.DialContext
	if open == nil {
		open = new(net.Dialer).DialContext
	}
	conn, err := open(ctx, network, addr)
	if err != nil {
		c.dialErr.Store(&err)
		return nil, err
	}
	return &socket{conn, context.AfterFunc(c.ctx, func() { _ = conn.Close() })}, nil
}

type socket struct {
	net.Conn
	forget func() bool // so that the Client does not keep the connection
}

func (s *socket) Close() error {
	s.forget()
	return s.Conn.Close()
}
