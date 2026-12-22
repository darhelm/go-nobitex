package stream

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	nobitex "github.com/darhelm/go-nobitex"
)

const bookData = `{"asks":[["45115.23","0.02273"],["45131.79","0.005401"]],"bids":[["45047.01","0.0235"]],"lastTradePrice":"45047","lastUpdate":1797897400971}`

const tickerData = `{"isClosed":false,"bestSell":"132495310570","bestBuy":"132240005960","volumeSrc":"20.2241819684","volumeDst":"2674602462865.225872567",
	"latest":"132240003760","mark":"131094823940","dayLow":"130000000000","dayHigh":"135000000000","dayOpen":"134819446690","dayClose":"132240003760","dayChange":"-1.91"}`

var (
	wantBook = nobitex.OrderBook{
		Bids:           []nobitex.Level{{Price: "45047.01", Amount: "0.0235"}},
		Asks:           []nobitex.Level{{Price: "45115.23", Amount: "0.02273"}, {Price: "45131.79", Amount: "0.005401"}},
		LastTradePrice: "45047",
		UpdatedAt:      time.UnixMilli(1797897400971).UTC(),
	}
	wantTicker = nobitex.Ticker{
		BestSell: "132495310570", BestBuy: "132240005960", VolumeSrc: "20.2241819684", VolumeDst: "2674602462865.225872567",
		Latest: "132240003760", Mark: "131094823940", DayLow: "130000000000", DayHigh: "135000000000", DayOpen: "134819446690",
		DayClose: "132240003760", DayChange: "-1.91",
	}
)

// to returns a handler that sends to a channel.
func to[T any](ch chan any) func(T) { return func(v T) { ch <- v } }

type channelTest struct {
	channel   string
	subscribe func(c *Client, out chan any) (*Subscription, error)
	data      string
	want      any
	bad       []string // must reach OnError, not the handler
}

var channelTests = []channelTest{
	{"public:orderbook-BTCUSDT",
		func(c *Client, out chan any) (*Subscription, error) {
			return c.SubscribeOrderBook("BTCUSDT", to[nobitex.OrderBook](out))
		},
		bookData, wantBook, []string{`{"asks":[]}`, `{"asks":null,"bids":[]}`, `{"asks":[["x","1"]],"bids":[]}`, `[]`}},
	{"public:orderbook-BTCUSDT-5-1000ms",
		func(c *Client, out chan any) (*Subscription, error) {
			return c.SubscribeOrderBookDepth("BTCUSDT", 5, time.Second, to[nobitex.OrderBook](out))
		},
		bookData, wantBook, []string{`{}`}},
	{"public:orderbook-1K_SHIBIRT-24-100ms",
		func(c *Client, out chan any) (*Subscription, error) {
			return c.SubscribeOrderBookDepth("1K_SHIBIRT", 24, 100*time.Millisecond, to[nobitex.OrderBook](out))
		},
		`{"asks":[],"bids":[],"lastTradePrice":"","lastUpdate":1}`,
		nobitex.OrderBook{Bids: []nobitex.Level{}, Asks: []nobitex.Level{}, UpdatedAt: time.UnixMilli(1).UTC()}, []string{`{}`}},
	{"public:trades-BTCIRT",
		func(c *Client, out chan any) (*Subscription, error) {
			return c.SubscribeTrades("BTCIRT", to[nobitex.Trade](out))
		},
		`{"price":"132495312850","time":1797897449705,"type":"buy","volume":"0.000038"}`,
		nobitex.Trade{Time: time.UnixMilli(1797897449705).UTC(), Price: "132495312850", Amount: "0.000038", Side: "buy"},
		[]string{`{}`, `{"price":null,"time":1,"type":"buy","volume":"1"}`, `{"price":"1","time":1,"type":"swap","volume":"1"}`, `{"price":"1","type":"buy","volume":"1"}`}},
	{"public:candle-BTCIRT-1",
		func(c *Client, out chan any) (*Subscription, error) {
			return c.SubscribeCandles("BTCIRT", "1", to[nobitex.Candle](out))
		},
		`{"t":1797897360,"o":13224000376.0,"h":13224000377.0,"l":13224000375.0,"c":13224000374.0,"v":0.0}`,
		nobitex.Candle{Time: time.Unix(1797897360, 0).UTC(), Open: "13224000376.0", High: "13224000377.0", Low: "13224000375.0", Close: "13224000374.0", Volume: "0.0"},
		[]string{`{}`, `{"t":1,"o":null,"h":1,"l":1,"c":1,"v":1}`, `{"o":1,"h":1,"l":1,"c":1,"v":1}`}},
	{"public:market-stats-BTCIRT",
		func(c *Client, out chan any) (*Subscription, error) {
			return c.SubscribeTicker("BTCIRT", to[nobitex.Ticker](out))
		},
		tickerData, wantTicker, []string{`[]`, `null`, `{"latest":"abc"}`}},
	{"public:market-stats-all",
		func(c *Client, out chan any) (*Subscription, error) {
			return c.SubscribeTickers(to[map[string]nobitex.Ticker](out))
		},
		`{"btc-rls":` + tickerData + `,"pmn-rls":{"isClosed":true,"isClosedReason":"NoData"}}`,
		map[string]nobitex.Ticker{"BTCIRT": wantTicker, "PMNIRT": {IsClosed: true, ClosedReason: "NoData"}},
		[]string{`null`, `{}`, `[]`, `{"btc":{}}`}},
	// The private messages are the examples of the API docs.
	{"private:orders#1987577c",
		func(c *Client, out chan any) (*Subscription, error) {
			return c.SubscribeMyOrders(c.ctx, to[OrderUpdate](out))
		},
		`{"amount":"0.0002","avgFilledPrice":"114879999920","clientOrderId":null,"dstCurrency":"rls","eventTime":1762779011366,"fee":"0.00000031",
		  "filledAmount":"0.0002","lastFillTime":1762779011258,"marketType":"Spot","orderId":278339,"orderType":"StopLimit","param1":"5","price":null,
		  "side":"Buy","srcCurrency":"btc","status":"Done","tradeAmount":"0.0002","tradeId":92547,"tradePrice":"114879999920"}`,
		OrderUpdate{
			OrderID: 278339, Symbol: "BTCIRT", Side: nobitex.SideBuy, Type: nobitex.OrderTypeStopLimit, TradeType: nobitex.TradeTypeSpot,
			Status: nobitex.OrderStatusDone, StopPrice: "5", Amount: "0.0002", FilledAmount: "0.0002", AveragePrice: "114879999920", Fee: "0.00000031",
			Time: time.UnixMilli(1762779011366).UTC(), LastFillTime: time.UnixMilli(1762779011258).UTC(),
			TradeID: 92547, TradePrice: "114879999920", TradeAmount: "0.0002",
		},
		[]string{`{}`, `null`, `{"status":"Done","orderId":1}`, `{"status":"Active","orderId":1,"side":"Buy","srcCurrency":"btc","dstCurrency":"rls","orderType":"Limit","amount":"x"}`}},
	{"private:trades#1987577c",
		func(c *Client, out chan any) (*Subscription, error) {
			return c.SubscribeMyTrades(c.ctx, to[MyTrade](out))
		},
		`{"srcCurrency":"btc","dstCurrency":"rls","timestamp":"2024-11-23T11:31:27.833000+00:00","time":1732361487833,"price":"66683959340","amount":"0.000404",
		  "total":"26940319.57336","type":"Sell","fee":"47150.7989334","id":12942226,"orderId":520305923,"isMaker":true}`,
		MyTrade{MyTrade: nobitex.MyTrade{
			ID: 12942226, OrderID: 520305923, Symbol: "BTCIRT", Side: nobitex.SideSell, Price: "66683959340", Amount: "0.000404",
			Total: "26940319.57336", Fee: "47150.7989334", Time: time.UnixMilli(1732361487833).UTC(),
		}, IsMaker: true},
		[]string{`{}`, `{"id":1,"type":"Sell","srcCurrency":"btc","dstCurrency":"rls","time":1,"price":"1"}`,
			`{"id":1,"type":"Sell","srcCurrency":"btc","dstCurrency":"rls","time":1,"price":"1","amount":"1"}`, // maker or taker?
			`{"type":"Sell","srcCurrency":"btc","dstCurrency":"rls","time":1,"price":"1","amount":"1","isMaker":true}`}},
}

func TestChannels(t *testing.T) {
	for _, tt := range channelTests {
		t.Run(tt.channel, func(t *testing.T) {
			s := newServer(t)
			failures := make(chan error, 10)
			opts := Options{URL: s.url(), OnError: func(err error) { failures <- err }}
			if strings.HasPrefix(tt.channel, "private:") {
				opts.API = newAPI(t, nil)
			}
			c := newTestClient(t, opts)
			out := make(chan any, 10)
			sub, err := tt.subscribe(c, out)
			if err != nil {
				t.Fatal(err)
			}
			if sub.Channel() != tt.channel {
				t.Errorf("Channel() = %q", sub.Channel())
			}
			connect(t, c)
			s.expect("subscribe " + tt.channel)
			s.last().send(push(tt.channel, compact(tt.data), 101))
			if got := receive(t, out); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %+v\nwant %+v", got, tt.want)
			}

			for i, bad := range append(tt.bad, `"text"`, `7`) {
				s.last().send(push(tt.channel, bad, 102+i))
				var channelErr *ChannelError
				if err := receive(t, failures); !errors.As(err, &channelErr) || channelErr.Channel != tt.channel || string(channelErr.Data) != bad || channelErr.Final {
					t.Errorf("%s: err = %+v", bad, err)
				}
			}
			// The stream goes on after unreadable messages.
			s.last().send(push(tt.channel, compact(tt.data), 200))
			receive(t, out)
			if len(out) != 0 {
				t.Errorf("an unreadable message reached the handler: %+v", <-out)
			}
		})
	}
}

func compact(s string) string { return strings.NewReplacer("\n", "", "\t", "").Replace(s) }

func TestFailedOrderUpdate(t *testing.T) {
	s := newServer(t)
	c := newTestClient(t, Options{URL: s.url(), API: newAPI(t, nil)})
	out := make(chan any, 1)
	if _, err := c.SubscribeMyOrders(t.Context(), to[OrderUpdate](out)); err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe private:orders#1987577c")
	s.last().send(push("private:orders#1987577c", `{"status":"Failed","code":"OverValueOrder","message":"Order Validation Failed","clientOrderId":"TestClientID"}`, 1))
	want := OrderUpdate{Status: OrderFailed, Code: "OverValueOrder", Message: "Order Validation Failed", ClientOrderID: "TestClientID"}
	if got := receive(t, out); got != want {
		t.Errorf("got %+v", got)
	}
}

func TestOddTimeDoesNotHideAnOrderUpdate(t *testing.T) {
	s := newServer(t)
	c := newTestClient(t, Options{URL: s.url(), API: newAPI(t, nil), OnError: func(err error) { t.Error(err) }})
	out := make(chan any, 1)
	if _, err := c.SubscribeMyOrders(t.Context(), to[OrderUpdate](out)); err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe private:orders#1987577c")
	s.last().send(push("private:orders#1987577c", `{"status":"Done","orderId":5,"side":"Buy","srcCurrency":"btc","dstCurrency":"rls","orderType":"Limit","amount":"1","eventTime":"soon"}`, 1))
	if got := receive(t, out).(OrderUpdate); got.OrderID != 5 || !got.Time.IsZero() {
		t.Errorf("got %+v", got)
	}
}

func TestInvalidSubscriptions(t *testing.T) {
	c := newTestClient(t, Options{})
	book := func(nobitex.OrderBook) {}
	for name, call := range map[string]func() (*Subscription, error){
		"empty symbol": func() (*Subscription, error) { return c.SubscribeOrderBook("", book) },
		// The server accepts these and then never sends anything.
		"lower case":     func() (*Subscription, error) { return c.SubscribeOrderBook("btcirt", book) },
		"dash":           func() (*Subscription, error) { return c.SubscribeTrades("BTC-IRT", func(nobitex.Trade) {}) },
		"ticker of all":  func() (*Subscription, error) { return c.SubscribeTicker("all", func(nobitex.Ticker) {}) },
		"nil handler":    func() (*Subscription, error) { return c.SubscribeOrderBook("BTCIRT", nil) },
		"levels":         func() (*Subscription, error) { return c.SubscribeOrderBookDepth("BTCIRT", 10, time.Second, book) },
		"interval":       func() (*Subscription, error) { return c.SubscribeOrderBookDepth("BTCIRT", 5, time.Minute, book) },
		"resolution":     func() (*Subscription, error) { return c.SubscribeCandles("BTCIRT", "7", func(nobitex.Candle) {}) },
		"orders, no API": func() (*Subscription, error) { return c.SubscribeMyOrders(t.Context(), func(OrderUpdate) {}) },
		"trades, no API": func() (*Subscription, error) { return c.SubscribeMyTrades(t.Context(), func(MyTrade) {}) },
	} {
		if sub, err := call(); err == nil || sub != nil || !strings.HasPrefix(err.Error(), "nobitex: ") {
			t.Errorf("%s: got %v, %v", name, sub, err)
		}
	}
	if _, err := c.SubscribeMyOrders(t.Context(), func(OrderUpdate) {}); !errors.Is(err, nobitex.ErrNoCredentials) {
		t.Errorf("err = %v, want ErrNoCredentials", err)
	}
	if _, err := c.SubscribeOrderBook("BTCIRT", book); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SubscribeOrderBook("BTCIRT", book); err == nil {
		t.Error("the same channel twice: want an error")
	}
	c.Close()
	if _, err := c.SubscribeOrderBook("BTCUSDT", book); !errors.Is(err, ErrClosed) {
		t.Errorf("after Close: err = %v", err)
	}
}

func TestUnsubscribe(t *testing.T) {
	s := newServer(t)
	c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { t.Errorf("OnError: %v", err) }})
	out := make(chan any, 10)
	subscribe := channelTests[0].subscribe
	const channel = "public:orderbook-BTCUSDT"
	sub, err := subscribe(c, out)
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + channel)
	sub.Unsubscribe()
	sub.Unsubscribe() // does nothing
	s.expect("unsubscribe " + channel)
	s.last().send(push(channel, bookData, 101))

	// The channel can be used again, also from an older handler.
	if _, err = subscribe(c, out); err != nil {
		t.Fatal(err)
	}
	s.expect("subscribe " + channel)
	s.last().send(push(channel, bookData, 102))
	receive(t, out)
	if len(out) != 0 {
		t.Error("a message arrived after Unsubscribe")
	}
}

func TestWaitingMessageIsDropped(t *testing.T) {
	for name, stop := range map[string]func(*Client, *Subscription){
		"Unsubscribe": func(_ *Client, sub *Subscription) { sub.Unsubscribe() },
		"Close":       func(c *Client, _ *Subscription) { c.Close() },
	} {
		s := newServer(t)
		c := newTestClient(t, Options{URL: s.url()})
		read, stopped, calls := make(chan any, 1), make(chan bool), make(chan int, 1)
		sub, err := subscribe(c, "public:x", func(n int) { calls <- n }, func(n int) (int, error) {
			read <- n
			<-stopped
			return n, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		connect(t, c)
		s.expect("subscribe public:x")
		s.last().send(push("public:x", "1", 101))
		receive(t, read)
		stop(c, sub)
		close(stopped)
		time.Sleep(10 * time.Millisecond)
		if len(calls) != 0 {
			t.Errorf("the handler ran after %s", name)
		}
	}
}

func TestUnsubscribeInsideHandler(t *testing.T) {
	s := newServer(t)
	c := newTestClient(t, Options{URL: s.url()})
	calls := make(chan int, 10)
	n := 0
	var sub *Subscription
	ready := make(chan struct{})
	sub, err := c.SubscribeOrderBook("BTCUSDT", func(nobitex.OrderBook) {
		<-ready
		n++
		calls <- n
		sub.Unsubscribe()
	})
	if err != nil {
		t.Fatal(err)
	}
	close(ready)
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	// Two messages in one frame, as the server sends them when it is busy.
	s.last().send(push(sub.Channel(), bookData, 101) + "\n" + push(sub.Channel(), bookData, 102))
	receive(t, calls)
	s.expect("unsubscribe " + sub.Channel())
	s.last().send("{}")
	s.expect("pong") // everything before it is handled
	if len(calls) != 0 {
		t.Error("the handler ran after Unsubscribe")
	}
}

func TestRejectedSubscription(t *testing.T) {
	s := newServer(t)
	s.onSubscribe = func(channel string) string {
		if strings.Contains(channel, "BTCIRT") {
			return `"error":{"code":103,"message":"permission denied"}` // as recorded
		}
		return ""
	}
	failures := make(chan error, 10)
	c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { failures <- err }})
	out := make(chan any, 1)
	for _, symbol := range []string{"BTCIRT", "BTCUSDT"} {
		if _, err := c.SubscribeOrderBook(symbol, to[nobitex.OrderBook](out)); err != nil {
			t.Fatal(err)
		}
	}
	connect(t, c)
	var channelErr *ChannelError
	if err := receive(t, failures); !errors.As(err, &channelErr) || channelErr.Channel != "public:orderbook-BTCIRT" ||
		!channelErr.Final || channelErr.Code != 103 || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("err = %+v", err)
	}
	s.expect("subscribe public:orderbook-BTCUSDT")
	s.last().send(push("public:orderbook-BTCUSDT", bookData, 1))
	receive(t, out)
	if len(failures) != 0 {
		t.Errorf("reported twice: %v", <-failures)
	}
	// The rejected channel can be tried again.
	if _, err := c.SubscribeOrderBook("BTCIRT", to[nobitex.OrderBook](out)); err != nil {
		t.Error(err)
	}
}

func TestTemporaryRefusalIsReportedAndTriedAgain(t *testing.T) {
	s := newServer(t)
	attempts := 0
	s.onSubscribe = func(string) string {
		if attempts++; attempts == 1 {
			return `"error":{"code":100,"message":"internal server error","temporary":true}`
		}
		return ""
	}
	failures, out := make(chan error, 10), make(chan any, 1)
	c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { failures <- err }})
	sub, err := channelTests[0].subscribe(c, out)
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	var channelErr *ChannelError
	if err := receive(t, failures); !errors.As(err, &channelErr) || channelErr.Final || channelErr.Code != 100 ||
		channelErr.Channel != sub.Channel() || err.Error() != "nobitex: channel "+sub.Channel()+": 100: internal server error" {
		t.Errorf("err = %+v", err)
	}
	s.expect("subscribe " + sub.Channel())
	s.expect("subscribe " + sub.Channel())
	s.last().send(push(sub.Channel(), bookData, 101))
	receive(t, out)
	if len(failures) != 0 {
		t.Errorf("the first successful subscription was reported: %v", <-failures)
	}
}

func TestExpiringSubscription(t *testing.T) {
	// Nobitex does not send this now.
	s := newServer(t)
	s.onSubscribe = func(string) string {
		return `"subscribe":{"recoverable":true,"epoch":"e","offset":1,"positioned":true,"expires":true}`
	}
	var sub *Subscription
	failures := make(chan error, 10)
	c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { sub.Unsubscribe(); failures <- err }})
	out := make(chan any, 100)
	sub, err := channelTests[0].subscribe(c, out)
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	for i := range 50 {
		s.last().send(push(sub.Channel(), bookData, 2+i))
		receive(t, out)
	}
	if err := receive(t, failures); !strings.HasPrefix(err.Error(), "nobitex: channel "+sub.Channel()) {
		t.Errorf("err = %v", err)
	}
	s.expect("unsubscribe " + sub.Channel())
	s.last().send("{}")
	s.expect("pong")
}

func TestOnSubscribe(t *testing.T) {
	s := newServer(t)
	calls := make(chan string, 10) // what the user sees, in order
	replies := 0
	s.onSubscribe = func(string) string {
		switch replies++; replies {
		case 2:
			return `"subscribe":{"recoverable":true,"epoch":"other","offset":500,"positioned":true,"was_recovering":true}`
		case 3:
			return `"subscribe":{"recoverable":true,"epoch":"other","offset":502,"positioned":true,"recovered":true,"was_recovering":true,` +
				`"publications":[{"data":7,"offset":502}]}`
		}
		return ""
	}
	c := newTestClient(t, Options{
		URL:       s.url(),
		OnConnect: func() { calls <- "connect" },
		// The library drops messages that arrive before the subscription is active.
		OnSubscribe: func(channel string) { calls <- "subscribe " + channel; s.last().send(push(channel, "1", 501)) },
		OnError: func(err error) {
			if errors.Is(err, ErrMessagesLost) {
				calls <- "lost"
			}
		},
	})
	if _, err := subscribe(c, "public:x", func(n int) { calls <- fmt.Sprint(n) }, func(n int) (int, error) { return n, nil }); err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	for i, want := range [][]string{
		{"connect", "subscribe public:x", "1"},
		{"connect", "lost", "subscribe public:x", "1"},
		{"connect", "subscribe public:x", "7", "1"},
	} {
		if i > 0 {
			_ = s.last().Close()
		}
		for _, w := range want {
			if got := receive(t, calls); got != w {
				t.Fatalf("connection %d: got %q, want %q", i+1, got, w)
			}
		}
	}
}

func TestOnSubscribeIsNotCalled(t *testing.T) {
	reject := func(s *server) {
		s.onSubscribe = func(string) string { return `"error":{"code":103,"message":"permission denied"}` }
	}
	lose := func(s *server) { s.onSubscribe = func(string) string { return `"subscribe":{}` } }
	for name, tt := range map[string]struct {
		prepare func(*server)
		stop    func(*Client, *Subscription) // in OnError
		calls   int
	}{
		"after a rejection":              {reject, func(*Client, *Subscription) {}, 0},
		"after Unsubscribe in OnError":   {lose, func(_ *Client, sub *Subscription) { sub.Unsubscribe() }, 1},
		"after Close in OnError":         {lose, func(c *Client, _ *Subscription) { c.Close() }, 1},
		"after both in the same OnError": {lose, func(c *Client, sub *Subscription) { sub.Unsubscribe(); c.Close() }, 1},
	} {
		s := newServer(t)
		tt.prepare(s)
		var c *Client
		var sub *Subscription
		subscribed, stopped := make(chan string, 10), make(chan bool, 10)
		c = newTestClient(t, Options{URL: s.url(), OnSubscribe: func(channel string) { subscribed <- channel }, OnError: func(err error) {
			var channelErr *ChannelError
			if errors.As(err, &channelErr) {
				tt.stop(c, sub)
				stopped <- true
			}
		}})
		sub, err := channelTests[0].subscribe(c, make(chan any, 1))
		if err != nil {
			t.Fatal(err)
		}
		connect(t, c)
		if tt.calls > 0 {
			receive(t, subscribed)
			_ = s.last().Close()
		}
		receive(t, stopped)
		time.Sleep(10 * time.Millisecond)
		if len(subscribed) != 0 {
			t.Errorf("%s: OnSubscribe was called", name)
		}
	}
}

func TestNothingIsReportedAfterUnsubscribe(t *testing.T) {
	s := newServer(t)
	read, stopped := make(chan bool, 1), make(chan bool)
	c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { t.Errorf("OnError: %v", err) }})
	sub, err := subscribe(c, "public:x", func(int) {}, func(int) (int, error) {
		read <- true
		<-stopped
		return 0, errors.New("unreadable")
	})
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe public:x")
	s.last().send(push("public:x", "1", 101))
	receive(t, read)
	sub.Unsubscribe()
	close(stopped)
	time.Sleep(10 * time.Millisecond)
}

func TestGapWithoutRecoveryIsReported(t *testing.T) {
	s := newServer(t)
	s.onSubscribe = func(string) string { return `"subscribe":{}` }
	lost := make(chan error, 10)
	c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) {
		if errors.Is(err, ErrMessagesLost) {
			lost <- err
		}
	}})
	sub, err := channelTests[0].subscribe(c, make(chan any, 1))
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	s.last().send("{}")
	s.expect("pong") // everything before it is handled
	if len(lost) != 0 {
		t.Error("the first subscription was reported as a gap")
	}
	_ = s.last().Close()
	receive(t, lost)
}

func TestRecoveredMessagesAreNoGap(t *testing.T) {
	s := newServer(t)
	var again atomic.Bool
	s.onSubscribe = func(channel string) string {
		if !again.Swap(true) {
			return ""
		}
		return `"subscribe":{"recoverable":true,"epoch":"bjInjyMm","offset":101,"positioned":true,"recovered":true,"was_recovering":true,` +
			`"publications":[{"data":` + bookData + `,"offset":101}]}`
	}
	out := make(chan any, 10)
	c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) {
		if errors.Is(err, ErrMessagesLost) {
			t.Error(err)
		}
	}})
	sub, err := channelTests[0].subscribe(c, out)
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	_ = s.last().Close()
	receive(t, out) // sent while the connection was down
}

func TestSubscriptionEndedByServer(t *testing.T) {
	s := newServer(t)
	failures := make(chan error, 10)
	c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { failures <- err }})
	sub, err := channelTests[0].subscribe(c, make(chan any, 1))
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	s.last().send(fmt.Sprintf(`{"push":{"channel":%q,"unsubscribe":{"code":2000,"reason":"server unsubscribe"}}}`, sub.Channel()))
	var channelErr *ChannelError
	if err := receive(t, failures); !errors.As(err, &channelErr) || !channelErr.Final || channelErr.Code != 2000 {
		t.Errorf("err = %+v", err)
	}
}

func TestEveryEndByTheServerIsReported(t *testing.T) {
	for push, want := range map[string]ChannelError{
		`{}`:                          {Code: 0},
		`{"reason":"moved"}`:          {Code: 0, Err: errors.New("moved")},
		`{"code":109}`:                {Code: 109},
		`{"code":1000,"reason":"x"}`:  {Code: 1000, Err: errors.New("x")},
		`{"code":2499,"reason":"ab"}`: {Code: 2499, Err: errors.New("ab")},
	} {
		s := newServer(t)
		failures := make(chan error, 10)
		c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { failures <- err }})
		sub, err := channelTests[0].subscribe(c, make(chan any, 1))
		if err != nil {
			t.Fatal(err)
		}
		connect(t, c)
		s.expect("subscribe " + sub.Channel())
		s.last().send(fmt.Sprintf(`{"push":{"channel":%q,"unsubscribe":%s}}`, sub.Channel(), push))
		var got *ChannelError
		if err := receive(t, failures); !errors.As(err, &got) || !got.Final || got.Code != want.Code || got.Err.Error() == "" ||
			want.Err != nil && got.Err.Error() != want.Err.Error() {
			t.Errorf("%s: err = %+v", push, err)
		}
		// The channel is free again.
		if _, err := channelTests[0].subscribe(c, make(chan any, 1)); err != nil {
			t.Errorf("%s: %v", push, err)
		}
		s.expect("subscribe " + sub.Channel())
		if len(failures) != 0 {
			t.Errorf("%s: reported again: %v", push, <-failures)
		}
	}
}

func TestLostMessagesAreReported(t *testing.T) {
	s := newServer(t)
	subscriptions := 0
	s.onSubscribe = func(string) string {
		if subscriptions++; subscriptions == 1 {
			return ""
		}
		return `"subscribe":{"recoverable":true,"epoch":"other","offset":500,"positioned":true,"was_recovering":true}`
	}
	failures := make(chan error, 10)
	c := newTestClient(t, Options{URL: s.url(), OnError: func(err error) { failures <- err }})
	sub, err := channelTests[0].subscribe(c, make(chan any, 1))
	if err != nil {
		t.Fatal(err)
	}
	connect(t, c)
	s.expect("subscribe " + sub.Channel())
	_ = s.last().Close()
	for {
		if err := receive(t, failures); errors.Is(err, ErrMessagesLost) {
			var channelErr *ChannelError
			if !errors.As(err, &channelErr) || channelErr.Channel != sub.Channel() || channelErr.Final {
				t.Errorf("err = %+v", err)
			}
			return
		}
	}
}
