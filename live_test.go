//go:build live

package nobitex

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// These tests read public data from the real exchange, without credentials:
//
//	go test -tags live -run TestLive -v .

// liveTransport is not http.DefaultTransport, because TestMain limits that one to
// this machine.
var liveTransport http.RoundTripper = &http.Transport{Proxy: http.ProxyFromEnvironment}

var livePaths = regexp.MustCompile(`^/(v3/orderbook/\w+|v2/depth/\w+|v2/trades/\w+|v2/options|market/stats|market/udf/history)$`)

// publicOnly rejects everything but GET requests for public data.
type publicOnly struct{}

func (publicOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	h := req.Header
	if req.Method != http.MethodGet || !livePaths.MatchString(req.URL.Path) ||
		h.Get("Authorization") != "" || h.Get("Nobitex-Key") != "" || h.Get("X-TOTP") != "" {
		return nil, fmt.Errorf("live tests must not send %s %s", req.Method, req.URL.Path)
	}
	return liveTransport.RoundTrip(req)
}

func liveClient(t *testing.T) *Client {
	t.Helper()
	c, err := NewClient(Options{HTTPClient: &http.Client{Transport: publicOnly{}, Timeout: 30 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLiveMapping(t *testing.T) {
	for _, p := range publicPayloads {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, DefaultBaseURL+p.path, nil)
		if strings.Contains(p.path, "udf") {
			req.URL.RawQuery += fmt.Sprintf("&to=%d", time.Now().Unix())
		}
		req.Header.Set("User-Agent", "TraderBot/go-nobitex-tests")
		resp, err := publicOnly{}.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %s, %v", p.path, resp.Status, err)
		}
		checkMapping(t, p, body)
		t.Logf("%s: %d bytes checked", p.path, len(body))
	}
}

func TestLiveMethods(t *testing.T) {
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	config, err := c.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	markets, err := c.Markets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tickers, err := c.Tickers(ctx, TickersQuery{})
	if err != nil {
		t.Fatal(err)
	}
	books, err := c.OrderBooks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d coins, %d markets, %d tickers, %d order books", len(config.Coins), len(markets), len(tickers), len(books))
	if len(config.Markets) != len(markets) {
		t.Errorf("Config has %d markets, Markets has %d", len(config.Markets), len(markets))
	}
	for symbol := range tickers {
		if !slices.ContainsFunc(markets, func(m Market) bool { return m.Symbol == symbol }) {
			t.Errorf("%s has a ticker but is not a market", symbol)
		}
	}

	book, err := c.OrderBook(ctx, "BTCIRT")
	if err != nil || len(book.Bids) == 0 || time.Since(book.UpdatedAt).Abs() > time.Hour {
		t.Errorf("OrderBook: %+v, %v", book, err)
	}
	depth, err := c.Depth(ctx, "BTCIRT")
	if err != nil || len(depth.Bids) == 0 || len(depth.Bids[0].Price) != len(book.Bids[0].Price) {
		t.Errorf("Depth: %+v, %v", depth, err)
	}
	trades, err := c.Trades(ctx, "BTCIRT")
	if err != nil || len(trades) == 0 || trades[0].Time.Before(trades[len(trades)-1].Time) {
		t.Errorf("Trades: %+v, %v", trades, err)
	}
	candles, err := c.Candles(ctx, "BTCIRT", "60", CandlesQuery{Limit: 10})
	if err != nil || len(candles) != 10 || candles[0].Time.After(candles[9].Time) {
		t.Errorf("Candles: %+v, %v", candles, err)
	}
	if _, err = c.OrderBook(ctx, "NOPE"); err == nil {
		t.Error("NOPE: want an error")
	} else {
		wantAPIError(t, err, http.StatusBadRequest, "InvalidSymbol")
	}
}
