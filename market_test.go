package nobitex

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// serve returns a client whose server answers with body.
func serve(t testing.TB, body string) (*Client, *recorder) {
	t.Helper()
	srv := replies(t, 200, body)
	return newTestClient(t, Options{BaseURL: srv.URL}), srv
}

func equal(t testing.TB, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestOrderBook(t *testing.T) {
	c, srv := serve(t, fixture(t, "orderbook.json"))
	book, err := c.OrderBook(t.Context(), "BTCUSDT")
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/v3/orderbook/BTCUSDT", "")

	var want struct {
		LastUpdate     int64
		LastTradePrice string
		Bids, Asks     [][2]string
	}
	if err := json.Unmarshal([]byte(fixture(t, "orderbook.json")), &want); err != nil {
		t.Fatal(err)
	}
	levels := func(pairs [][2]string) (out []Level) {
		for _, p := range pairs {
			out = append(out, Level{p[0], p[1]})
		}
		return out
	}
	equal(t, *book, OrderBook{
		Bids:           levels(want.Bids),
		Asks:           levels(want.Asks),
		LastTradePrice: want.LastTradePrice,
		UpdatedAt:      time.UnixMilli(want.LastUpdate).UTC(),
	})
	if len(book.Bids) == 0 || len(book.Asks) == 0 {
		t.Error("the fixture has no levels")
	}
}

func TestOrderBooks(t *testing.T) {
	c, srv := serve(t, fixture(t, "orderbooks.json"))
	books, err := c.OrderBooks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/v3/orderbook/all", "")
	equal(t, slices.Sorted(maps.Keys(books)), []string{"BTCIRT", "BTCUSDT", "NXSTOREIRT"})
	equal(t, books["BTCIRT"].Bids[0], Level{"132200026690", "0.004754"})
	equal(t, books["BTCUSDT"].Asks[1], Level{"44979", "0.121794"})
	equal(t, books["NXSTOREIRT"], OrderBook{Bids: []Level{}, Asks: []Level{}, UpdatedAt: time.UnixMilli(1797896601202).UTC()})
}

func TestDepth(t *testing.T) {
	c, srv := serve(t, fixture(t, "depth.json"))
	depth, err := c.Depth(t.Context(), "BTCUSDT")
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/v2/depth/BTCUSDT", "")
	equal(t, *depth, OrderBook{
		// Nobitex sends these bids from the lowest price up.
		Bids:           []Level{{"44250", "2.065636"}, {"44230", "2.066031"}},
		Asks:           []Level{{"44978.99", "0.007024"}, {"44979", "0.128818"}},
		LastTradePrice: "44950.79",
		UpdatedAt:      time.UnixMilli(1797896621264).UTC(),
	})
}

func TestDepthKeepsBestFirst(t *testing.T) {
	c, _ := serve(t, `{"bids":[["100","1"],["99.5","2"],["9","3"]],"asks":[]}`)
	depth, err := c.Depth(t.Context(), "X")
	if err != nil {
		t.Fatal(err)
	}
	equal(t, depth.Bids, []Level{{"100", "1"}, {"99.5", "2"}, {"9", "3"}})
}

func TestTrades(t *testing.T) {
	c, srv := serve(t, fixture(t, "trades.json"))
	trades, err := c.Trades(t.Context(), "BTCUSDT")
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/v2/trades/BTCUSDT", "")
	equal(t, trades, []Trade{
		{time.UnixMilli(1797896381051).UTC(), "44930.52", "0.003502", SideSell},
		{time.UnixMilli(1797896317925).UTC(), "44930.05", "0.00071", SideSell},
		{time.UnixMilli(1797896175236).UTC(), "44979", "0.006414", SideBuy},
	})
}

func TestSymbolIsEscaped(t *testing.T) {
	c, srv := serve(t, `{"trades":[]}`)
	if _, err := c.Trades(t.Context(), "A/../B?x=1"); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/v2/trades/A%2F..%2FB%3Fx=1", "")
}

func TestTickers(t *testing.T) {
	c, srv := serve(t, fixture(t, "stats.json"))
	tickers, err := c.Tickers(t.Context(), TickersQuery{SrcCurrencies: []string{"btc", "1k_shib"}, DstCurrencies: []string{"rls", "usdt"}})
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/market/stats?dstCurrency=rls%2Cusdt&srcCurrency=btc%2C1k_shib", "")
	equal(t, tickers, map[string]Ticker{
		"BTCUSDT": {
			BestSell: "44978.99", BestBuy: "44955.48", VolumeSrc: "57.3189852986", VolumeDst: "2599071.2108627306",
			Latest: "44950.79", Mark: "44988.67", DayLow: "44600", DayHigh: "46288", DayOpen: "46271.57", DayClose: "44950.79", DayChange: "-2.85",
		},
		"BTCIRT": {
			BestSell: "132399999970", BestBuy: "132200016730", VolumeSrc: "20.1569200155", VolumeDst: "2665693913641.041096821",
			Latest: "132200015320", Mark: "130992610670", DayLow: "130000000000", DayHigh: "135000000000", DayOpen: "134819446690", DayClose: "132200015320", DayChange: "-1.94",
		},
		"1K_SHIBIRT": {
			BestSell: "9227", BestBuy: "9208", VolumeSrc: "15904331.1600859686", VolumeDst: "145473828883.1682788186",
			Latest: "9230", Mark: "9111", DayLow: "8984", DayHigh: "9350", DayOpen: "9289", DayClose: "9230", DayChange: "-0.64",
		},
		"PMNIRT": {IsClosed: true, ClosedReason: "NoData"},
		"NXMETALUSDT": {
			IsClosed: true, BestSell: "0", BestBuy: "0", VolumeSrc: "0", VolumeDst: "0",
			Latest: "0", DayLow: "0", DayHigh: "0", DayOpen: "0", DayClose: "0", DayChange: "0",
		},
	})

	if _, err := c.Tickers(t.Context(), TickersQuery{}); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/market/stats", "")
}

func TestCandles(t *testing.T) {
	c, srv := serve(t, fixture(t, "candles.json"))
	candles, err := c.Candles(t.Context(), "BTCIRT", "D", CandlesQuery{
		From: time.Unix(1797539400, 0), To: time.Unix(1797885000, 0), Limit: 5, Page: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/market/udf/history?countback=5&from=1797539400&page=2&resolution=D&symbol=BTCIRT&to=1797885000", "")
	if len(candles) != 5 {
		t.Fatalf("%d candles", len(candles))
	}
	equal(t, candles[0], Candle{
		Time: time.Unix(1797539400, 0).UTC(), Open: "13525099999.0", High: "13559996959.0", Low: "12900000011.0", Close: "13240133625.0", Volume: "23.616985613",
	})
	equal(t, candles[4].Close, "13220001532.0")
}

func TestCandlesDefaults(t *testing.T) {
	c, srv := serve(t, fixture(t, "candles_no_data.json"))
	before := time.Now().Unix()
	candles, err := c.Candles(t.Context(), "BTCIRT", "60", CandlesQuery{})
	if err != nil || len(candles) != 0 {
		t.Errorf("got %v, %v", candles, err)
	}
	target := srv.last(t).Target
	prefix, to, _ := strings.Cut(target, "&to=")
	if prefix != "/market/udf/history?resolution=60&symbol=BTCIRT" {
		t.Errorf("target = %s", target)
	}
	var unix int64
	if err := json.Unmarshal([]byte(to), &unix); err != nil || unix < before || unix > before+5 {
		t.Errorf("to = %q, want the current time", to)
	}
}

func TestCandlesError(t *testing.T) {
	c, _ := serve(t, fixture(t, "candles_error.json"))
	_, err := c.Candles(t.Context(), "BTCIRT", "7", CandlesQuery{})
	if got := wantAPIError(t, err, 200, ""); got.Message != "Invalid resolution!" || !strings.Contains(string(got.Body), "errmsg") {
		t.Errorf("got %+v", got)
	}
}

func TestMarkets(t *testing.T) {
	c, srv := serve(t, fixture(t, "options.json"))
	markets, err := c.Markets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/v2/options", "")
	rial := func(symbol, src, amount, price string) Market {
		return Market{symbol, src, "rls", amount, price, "500000", "50000000000"}
	}
	equal(t, markets, []Market{
		rial("1K_SHIBIRT", "1k_shib", "1", "1"),
		rial("BTCIRT", "btc", "0.000001", "10"),
		{"BTCUSDT", "btc", "usdt", "0.000001", "0.01", "0.5", "200000"},
		rial("USDTIRT", "usdt", "0.01", "10"),
	})
}

func TestConfig(t *testing.T) {
	c, srv := serve(t, fixture(t, "options.json"))
	config, err := c.Config(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/v2/options", "")
	equal(t, config.Currencies, []string{"rls", "btc", "eth"})
	equal(t, config.ActiveCurrencies, []string{"rls", "btc", "eth"})
	equal(t, config.TestingCurrencies, []string{"nxfix", "nxtech", "marscoin"})
	equal(t, len(config.Markets), 4)
	equal(t, len(config.FeeLevels), 7)
	equal(t, config.FeeLevels[1], FeeLevel{MinVolume: "1000000000", MakerRial: "0.17", TakerRial: "0.2", MakerTether: "0.095", TakerTether: "0.12"})
	equal(t, len(config.Coins), 4)
	dai := config.Coins[0]
	equal(t, dai.Networks[0], Network{
		Network: "ARB", Name: "Arbitrum one", DepositEnabled: true, WithdrawEnabled: true, MinConfirmations: 20,
		DepositMin: "0.01", WithdrawMin: "2", WithdrawMax: "2000", WithdrawFee: "1", WithdrawStep: "0.00000001",
		AddressRegex: "^0x[0-9A-Fa-f]{40}$", ContractAddress: "0xda10009cbd5d07dd0cecc66161fc93d7c9000da1", Decimals: 18,
	})
	// Nobitex sends these three with underscores, such as "4_000_0.00000000".
	rial := config.Coins[3].Networks[0]
	equal(t, [3]string{rial.WithdrawFee, rial.WithdrawMin, rial.WithdrawMax}, [3]string{"40000.00000000", "150000.00000000", "5000000000.00000000"})
	dai.Networks = nil
	equal(t, dai, Coin{Currency: "dai", Name: "Dai", Scale: "1", DisplayPrecision: "0.01", DefaultNetwork: "ETH"})
}

func TestSymbol(t *testing.T) {
	for want, pair := range map[string][2]string{"BTCIRT": {"btc", "rls"}, "BTCUSDT": {"BTC", "usdt"}, "1K_SHIBIRT": {"1k_shib", "RLS"}} {
		if got := Symbol(pair[0], pair[1]); got != want {
			t.Errorf("Symbol(%v) = %q, want %q", pair, got, want)
		}
	}
}

// marketCalls has one call per market method.
var marketCalls = map[string]func(context.Context, *Client) (any, error){
	"OrderBook":  func(ctx context.Context, c *Client) (any, error) { return c.OrderBook(ctx, "BTCUSDT") },
	"OrderBooks": func(ctx context.Context, c *Client) (any, error) { return c.OrderBooks(ctx) },
	"Depth":      func(ctx context.Context, c *Client) (any, error) { return c.Depth(ctx, "BTCUSDT") },
	"Trades":     func(ctx context.Context, c *Client) (any, error) { return c.Trades(ctx, "BTCUSDT") },
	"Tickers":    func(ctx context.Context, c *Client) (any, error) { return c.Tickers(ctx, TickersQuery{}) },
	"Candles": func(ctx context.Context, c *Client) (any, error) {
		return c.Candles(ctx, "BTCUSDT", "D", CandlesQuery{})
	},
	"Markets": func(ctx context.Context, c *Client) (any, error) { return c.Markets(ctx) },
	"Config":  func(ctx context.Context, c *Client) (any, error) { return c.Config(ctx) },
}

func TestMarketDataNeverReturnsUnreadableDataAsEmpty(t *testing.T) {
	bodies := map[string][]string{
		"OrderBook": {`{"asks":[]}`, `{"bids":[],"asks":null}`, `{"bids":[["x","1"]],"asks":[]}`, `{"bids":{},"asks":[]}`,
			`{"bids":[],"asks":[],"lastUpdate":"soon"}`, `{"bids":[],"asks":[],"lastTradePrice":"abc"}`},
		"OrderBooks": {`{"status":"ok","BTCUSDT":{"bids":[]}}`, `{"status":"ok","BTCUSDT":null}`, `{"status":"ok","BTCUSDT":[]}`},
		"Depth":      {`{"asks":[]}`},
		"Trades": {`{"trades":null}`, `{"trades":{}}`, `{"trades":[{"time":1,"price":"1","volume":"1","type":"swap"}]}`,
			`{"trades":[{"time":1,"price":null,"volume":"1","type":"buy"}]}`, `{"trades":[{"price":"1","volume":"1","type":"buy"}]}`},
		"Tickers": {`{"stats":null}`, `{"stats":[]}`, `{"stats":{"btcusdt":{}}}`, `{"stats":{"btc-usdt":{"isClosed":false,"latest":"n/a"}}}`, `{"stats":{"btc-usdt":{"latest":"1"}}}`},
		"Candles": {`{"s":"ok"}`, `{"s":"ok","t":[1],"o":[1],"h":[1],"l":[1],"c":[1],"v":[]}`, `{"s":"ok","t":[1],"o":[null],"h":[1],"l":[1],"c":[1],"v":[1]}`, `{"s":"later"}`},
		"Markets": {`{"nobitex":{}}`, `{"nobitex":{"minOrders":{"rls":"1"},"amountPrecisions":{"BTCXYZ":"1"},"pricePrecisions":{"BTCXYZ":"1"}}}`,
			`{"nobitex":{"minOrders":{"rls":"1"},"amountPrecisions":{"BTCIRT":"1"},"pricePrecisions":{}}}`},
		"Config": {`{"coins":null,"nobitex":{}}`},
	}
	for name, call := range marketCalls {
		if len(bodies[name]) == 0 {
			t.Errorf("%s has no cases", name)
		}
		for _, body := range append(bodies[name], `{}`, `[]`, `null`, ``, `{"status":"ok"`, `<html>`) {
			c, _ := serve(t, body)
			got, err := call(t.Context(), c)
			var decodeErr *DecodeError
			if !errors.As(err, &decodeErr) {
				t.Errorf("%s: %s: got %+v, %v, want a *DecodeError", name, body, got, err)
				continue
			}
			if !strings.HasPrefix(err.Error(), "nobitex: "+name+": ") || string(decodeErr.Body) != body {
				t.Errorf("%s: %s: err = %v, body = %s", name, body, err, decodeErr.Body)
			}
		}
	}
}

func TestMarketErrors(t *testing.T) {
	for name, call := range marketCalls {
		srv := replies(t, 400, fixture(t, "error_symbol.json"))
		c := newTestClient(t, Options{BaseURL: srv.URL})
		_, err := call(t.Context(), c)
		wantAPIError(t, err, 400, "InvalidSymbol")
		if err != nil && !strings.HasPrefix(err.Error(), "nobitex: "+name+": ") {
			t.Errorf("%s: err = %v", name, err)
		}

		srv = replies(t, 503, "")
		_, _ = call(t.Context(), newTestClient(t, Options{BaseURL: srv.URL}))
		if srv.count() != 3 {
			t.Errorf("%s: %d requests after 503, want 3", name, srv.count())
		}
	}
}

func TestMarketArguments(t *testing.T) {
	c, srv := serve(t, `{}`)
	ctx := t.Context()
	for name, call := range map[string]func() error{
		"empty symbol":     func() error { _, err := c.OrderBook(ctx, ""); return err },
		"all":              func() error { _, err := c.OrderBook(ctx, "all"); return err },
		"depth":            func() error { _, err := c.Depth(ctx, ""); return err },
		"trades":           func() error { _, err := c.Trades(ctx, ""); return err },
		"candles symbol":   func() error { _, err := c.Candles(ctx, "", "D", CandlesQuery{}); return err },
		"empty resolution": func() error { _, err := c.Candles(ctx, "BTCIRT", "", CandlesQuery{}); return err },
		"negative limit":   func() error { _, err := c.Candles(ctx, "BTCIRT", "D", CandlesQuery{Limit: -1}); return err },
	} {
		if err := call(); err == nil || !strings.HasPrefix(err.Error(), "nobitex: ") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if srv.count() != 0 {
		t.Errorf("%d requests were sent", srv.count())
	}
}
