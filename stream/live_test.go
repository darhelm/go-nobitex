//go:build live

package stream

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	nobitex "github.com/darhelm/go-nobitex"
)

// This test reads public channels of the real exchange, without a token:
//
//	go test -tags live -run TestLive -v ./stream

// liveDial is nil for the default connection.
var liveDial func(ctx context.Context, network, addr string) (net.Conn, error)

// liveDuration covers three server pings.
var liveDuration = 80 * time.Second

func TestLivePublicChannels(t *testing.T) {
	var connects, books, depths, trades, candles, tickers, all atomic.Int64
	c, err := New(Options{
		DialContext:  liveDial,
		OnConnect:    func() { connects.Add(1) },
		OnDisconnect: func(e *DisconnectError) { t.Errorf("disconnected: %+v", e) },
		OnError:      func(err error) { t.Error(err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	must := func(_ *Subscription, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(c.SubscribeOrderBook("BTCUSDT", func(b nobitex.OrderBook) {
		if books.Add(1); len(b.Bids) == 0 || time.Since(b.UpdatedAt).Abs() > time.Minute {
			t.Errorf("order book: %+v", b)
		}
	}))
	must(c.SubscribeOrderBookDepth("BTCUSDT", 5, time.Second, func(b nobitex.OrderBook) {
		if depths.Add(1); len(b.Bids) > 5 || len(b.Asks) > 5 {
			t.Errorf("order book of 5 levels: %+v", b)
		}
	}))
	for _, symbol := range []string{"BTCIRT", "USDTIRT"} {
		must(c.SubscribeTrades(symbol, func(nobitex.Trade) { trades.Add(1) }))
	}
	must(c.SubscribeCandles("BTCIRT", "1", func(nobitex.Candle) { candles.Add(1) }))
	must(c.SubscribeTicker("BTCIRT", func(nobitex.Ticker) { tickers.Add(1) }))
	must(c.SubscribeTickers(func(m map[string]nobitex.Ticker) {
		if all.Add(1); m["BTCIRT"].Latest == "" {
			t.Error("the tickers have no BTCIRT")
		}
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(liveDuration)
	t.Logf("%d connections; messages: %d order books, %d with 5 levels, %d trades, %d candles, %d tickers, %d of all tickers",
		connects.Load(), books.Load(), depths.Load(), trades.Load(), candles.Load(), tickers.Load(), all.Load())
	if books.Load() == 0 || depths.Load() == 0 || candles.Load() == 0 || tickers.Load() == 0 || all.Load() == 0 {
		t.Error("a channel sent nothing")
	}
}
