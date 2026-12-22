package nobitex

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/darhelm/go-nobitex/internal/wire"
)

// canned answers every request with the same body, without a network.
type canned string

func (body canned) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body))), ContentLength: int64(len(body))}, nil
}

func benchClient(b *testing.B, body string, opts Options) *Client {
	opts.HTTPClient = &http.Client{Transport: canned(body)}
	b.ReportAllocs()
	return newTestClient(b, opts)
}

func BenchmarkOrderBook(b *testing.B) {
	side := "[" + strings.TrimSuffix(strings.Repeat(`["44978.99","0.007024"],`, 24), ",") + "]"
	c := benchClient(b, `{"status":"ok","lastUpdate":1797896622972,"lastTradePrice":"44950.79","bids":`+side+`,"asks":`+side+`}`, Options{})
	for b.Loop() {
		if _, err := c.OrderBook(context.Background(), "BTCUSDT"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSignedRequest(b *testing.B) {
	c := benchClient(b, `{"status":"ok"}`, Options{APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey})
	for b.Loop() {
		if _, err := c.do(context.Background(), writeRequest); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkOrderBookDecode(b *testing.B) {
	side := "[" + strings.TrimSuffix(strings.Repeat(`["44978.99","0.007024"],`, 24), ",") + "]"
	data := []byte(`{"status":"ok","lastUpdate":1797896622972,"lastTradePrice":"44950.79","bids":` + side + `,"asks":` + side + `}`)
	b.ReportAllocs()
	for b.Loop() {
		var book wire.Book[Level]
		if err := json.Unmarshal(data, &book); err != nil {
			b.Fatal(err)
		}
	}
}
