package stream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	nobitex "github.com/darhelm/go-nobitex"
)

const tradeData = `{"price":"1","time":1,"type":"buy","volume":"%d"}`

func newLimitedClient(t testing.TB, opts Options, l limits) *Client {
	t.Helper()
	if opts.DialContext == nil {
		opts.DialContext = dialLoopback
	}
	c, err := newClient(opts, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// The callbacks take much longer than the server has time to answer.
func TestSlowCallbacksKeepTheConnection(t *testing.T) {
	const channels = 40
	slow := func() { time.Sleep(5 * time.Millisecond) }
	s := newServer(t)
	connects, disconnects := 0, 0
	subscribed, lost := make(chan string, 2*channels), make(chan bool, channels)
	got := make(chan string, channels)
	c := newLimitedClient(t, Options{
		URL:          s.url(),
		OnConnect:    func() { connects++ },
		OnDisconnect: func(*DisconnectError) { disconnects++ },
		OnSubscribe:  func(channel string) { slow(); subscribed <- channel },
		OnError: func(err error) {
			slow()
			if errors.Is(err, ErrMessagesLost) {
				lost <- true
			}
		},
	}, limits{reply: 50 * time.Millisecond, token: time.Second, messages: 1000})
	for i := range channels {
		if _, err := c.SubscribeTrades(fmt.Sprintf("M%dIRT", i), func(tr nobitex.Trade) { slow(); got <- tr.Amount }); err != nil {
			t.Fatal(err)
		}
	}
	connect(t, c)
	for range channels {
		receive(t, subscribed)
	}
	_ = s.last().Close()
	for range channels {
		receive(t, lost)
		receive(t, subscribed)
	}
	for i := range channels {
		s.last().send(push(fmt.Sprintf("public:trades-M%dIRT", i), fmt.Sprintf(tradeData, i), 101))
	}
	for i := range channels {
		if a := receive(t, got); a != fmt.Sprint(i) {
			t.Fatalf("got message %s, want %d", a, i)
		}
	}
	if connects != 2 || disconnects != 1 {
		t.Errorf("%d connections and %d disconnects, want 2 and 1", connects, disconnects)
	}
}

func TestSubscribeDuringALongCallback(t *testing.T) {
	s := newServer(t)
	started, finish, got := make(chan bool), make(chan bool), make(chan bool, 1)
	c := newLimitedClient(t, Options{URL: s.url(), OnDisconnect: func(e *DisconnectError) { t.Errorf("OnDisconnect: %v", e) }},
		limits{reply: 20 * time.Millisecond, token: time.Second, messages: 10})
	if _, err := c.SubscribeTrades("BTCIRT", func(nobitex.Trade) { close(started); <-finish }); err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe public:trades-BTCIRT")
	s.last().send(push("public:trades-BTCIRT", fmt.Sprintf(tradeData, 1), 101))
	receive(t, started)
	if _, err := c.SubscribeTrades("ETHIRT", func(nobitex.Trade) { got <- true }); err != nil {
		t.Fatal(err)
	}
	s.expect("subscribe public:trades-ETHIRT")
	time.Sleep(50 * time.Millisecond)
	s.last().send(push("public:trades-ETHIRT", fmt.Sprintf(tradeData, 1), 101))
	s.last().send("{}")
	s.expect("pong") // also while the callback runs
	close(finish)
	receive(t, got)
}

func TestTokenRequestThatNeverEnds(t *testing.T) {
	var n atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 2 {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			return
		}
		_, _ = fmt.Fprintf(w, `{"status":"ok","token":"token-%d"}`, n.Load())
	}))
	defer api.Close()
	rest, err := nobitex.NewClient(nobitex.Options{BaseURL: api.URL, Token: "x", MaxRetries: -1, HTTPClient: &http.Client{}})
	if err != nil {
		t.Fatal(err)
	}
	s := newServer(t)
	s.onConnect = func(n int, token string) string {
		if n > 1 && token == "token-1" {
			return `"error":{"code":109,"message":"token expired"}`
		}
		return ""
	}
	connects, failures := make(chan bool, 10), make(chan error, 10)
	c := newLimitedClient(t, Options{URL: s.url(), API: rest, OnConnect: func() { connects <- true }, OnError: func(err error) { failures <- err }},
		limits{reply: time.Second, token: 30 * time.Millisecond, messages: 10})
	connect(t, c)
	receive(t, connects)
	_ = s.last().Close()
	for !errors.Is(receive(t, failures), context.DeadlineExceeded) {
	}
	receive(t, connects)
}

// record returns a queue call that notes its number.
func record(got *[]int, n int) func() { return func() { *got = append(*got, n) } }

func TestQueueOrder(t *testing.T) {
	q := newQueue(10)
	var got []int
	done, gate := make(chan bool), make(chan bool)
	q.push(call{run: func() { <-gate }})
	want := make([]int, 100)
	for i := range want {
		want[i] = i
		q.push(call{run: record(&got, i)}) // events do not wait for room
	}
	q.push(call{run: func() { close(done) }, last: true})
	q.push(call{run: func() { t.Error("a call ran after the last one") }})
	close(gate)
	receive(t, done)
	if !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestFullQueue(t *testing.T) {
	for name, stop := range map[string]func(*queue, *Subscription){
		"room":        nil,
		"Close":       func(q *queue, _ *Subscription) { q.close() },
		"Unsubscribe": func(q *queue, s *Subscription) { q.end(s) },
	} {
		q, s := newQueue(3), new(Subscription)
		started, gate := make(chan bool), make(chan bool)
		var ran, late atomic.Int32
		message := call{sub: s, message: true, run: func() { ran.Add(1) }}
		q.push(call{sub: s, message: true, run: func() { close(started); <-gate }})
		receive(t, started) // it no longer counts
		for range 3 {
			q.push(message)
		}
		q.push(call{sub: s, run: func() {}}) // an event does not wait
		pushed := make(chan bool)
		go func() {
			q.push(call{sub: s, message: true, run: func() { late.Add(1) }})
			close(pushed)
		}()
		select {
		case <-pushed:
			t.Errorf("%s: a message was added to a full queue", name)
		case <-time.After(10 * time.Millisecond):
		}
		if stop != nil {
			stop(q, s)
			<-pushed // before the running call ends
		}
		close(gate)
		<-pushed
		for q.busy() {
			time.Sleep(time.Millisecond)
		}
		want := [2]int32{3, 1}
		if stop != nil {
			want = [2]int32{}
		}
		if got := [2]int32{ran.Load(), late.Load()}; got != want {
			t.Errorf("%s: %d and %d calls", name, ran.Load(), late.Load())
		}
	}
}

func (q *queue) busy() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.running
}

// After Close or Unsubscribe, only a call that has already begun can go on.
func TestNothingStartsLate(t *testing.T) {
	for name, stop := range map[string]func(*queue, *Subscription){
		"Close":       func(q *queue, _ *Subscription) { q.close() },
		"Unsubscribe": func(q *queue, s *Subscription) { q.end(s) },
	} {
		for range 500 {
			q, s := newQueue(5), new(Subscription)
			var calls, running atomic.Int32
			var wg sync.WaitGroup
			started := make(chan bool, 100)
			for range 3 {
				wg.Go(func() {
					for range 30 {
						q.push(call{sub: s, message: true, run: func() {
							if running.Add(1) != 1 {
								t.Error("two calls ran at the same time")
							}
							calls.Add(1)
							started <- true
							running.Add(-1)
						}})
					}
				})
			}
			<-started
			stop(q, s)
			before := calls.Load()
			wg.Wait()
			for q.busy() {
				time.Sleep(time.Microsecond)
			}
			if late := calls.Load() - before; late > 1 {
				t.Fatalf("%d calls started after %s", late, name)
			}
		}
	}
}

func TestQueueLeavesNoGoroutine(t *testing.T) {
	q := newQueue(5)
	done := make(chan bool)
	q.push(call{run: func() { close(done) }})
	receive(t, done)
	for i := 0; q.busy(); i++ {
		if i > 1000 {
			t.Fatal("the queue is empty, but its goroutine still runs")
		}
		time.Sleep(time.Millisecond)
	}
}

// While the handler is busy, neither readable nor unreadable messages pile up.
func TestMessagesDoNotPileUp(t *testing.T) {
	for name, format := range map[string]string{"messages": tradeData, "unreadable messages": `{"volume":"%d"}`} {
		s := newServer(t)
		started, gate, calls := make(chan bool, 20), make(chan bool), make(chan bool, 20)
		handle := func() { started <- true; <-gate; calls <- true }
		c := newLimitedClient(t, Options{URL: s.url(), OnError: func(error) { handle() }}, limits{token: time.Second, messages: 2})
		if _, err := c.SubscribeTrades("BTCIRT", func(nobitex.Trade) { handle() }); err != nil {
			t.Fatal(err)
		}
		connect(t, c)
		s.expect("subscribe public:trades-BTCIRT")
		for i := range 10 {
			s.last().send(push("public:trades-BTCIRT", fmt.Sprintf(format, i), 101+i))
		}
		receive(t, started)
		time.Sleep(20 * time.Millisecond)
		c.queue.mu.Lock()
		if n := len(c.queue.calls); n != 2 {
			t.Errorf("%d %s wait, want 2", n, name)
		}
		c.queue.mu.Unlock()
		close(gate)
		for range 10 {
			receive(t, calls)
		}
	}
}

func TestConnectDoesNotWaitForOnConnect(t *testing.T) {
	gate, done := make(chan bool), make(chan bool)
	c := newTestClient(t, Options{URL: newServer(t).url(), OnConnect: func() { <-gate; close(done) }})
	connect(t, c)
	close(gate)
	receive(t, done)
}

// Every message before the end is handled, and OnDisconnect comes last.
func TestMessagesBeforeAFinalDisconnectAreHandled(t *testing.T) {
	s := newServer(t)
	gate, events := make(chan bool), make(chan string, 10)
	var c *Client
	c = newTestClient(t, Options{URL: s.url(), OnError: func(err error) { t.Errorf("OnError: %v", err) }, OnDisconnect: func(e *DisconnectError) {
		if _, err := c.SubscribeTrades("ETHIRT", func(nobitex.Trade) {}); !errors.Is(err, ErrClosed) {
			t.Errorf("err = %v, want ErrClosed", err)
		}
		events <- fmt.Sprint(e.Final)
	}})
	if _, err := c.SubscribeTrades("BTCIRT", func(tr nobitex.Trade) { <-gate; events <- tr.Amount }); err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe public:trades-BTCIRT")
	var text []string
	for i := range 3 {
		text = append(text, push("public:trades-BTCIRT", fmt.Sprintf(tradeData, i), 101+i))
	}
	s.last().send(strings.Join(text, "\n"))
	s.last().send(`{"push":{"disconnect":{"code":3500,"reason":"x"}}}`)
	for !c.closed.Load() {
		time.Sleep(time.Millisecond)
	}
	close(gate)
	for _, want := range []string{"0", "1", "2", "true"} {
		if got := receive(t, events); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	time.Sleep(20 * time.Millisecond) // for an error that should not come
}

// A callback can end its goroutine, for example with t.Fatal.
func TestCallbackThatEndsItsGoroutine(t *testing.T) {
	q, done := newQueue(5), make(chan struct{})
	q.push(call{run: runtime.Goexit})
	q.push(call{run: func() { close(done) }})
	receive(t, done)
}
