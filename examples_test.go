package nobitex_test

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darhelm/go-nobitex"
)

func buy(ctx context.Context, client *nobitex.Client, id string) (*nobitex.Order, error) {
	order, err := client.PlaceOrder(ctx, nobitex.OrderRequest{
		SrcCurrency: "btc", DstCurrency: "usdt", Side: nobitex.SideBuy, Type: nobitex.OrderTypeLimit,
		Amount: "0.001", Price: "40000", ClientOrderID: id,
	})
	if !mayExist(err) {
		return order, err // placed, or this request placed nothing
	}

	// The order may exist. The old context may have ended, so use a new one.
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	for range 3 {
		if found, findErr := findOrder(lookup, client, id); findErr == nil && found != nil {
			return found, nil
		}
		select {
		case <-time.After(5 * time.Second): // it can appear late
		case <-lookup.Done():
		}
	}
	return nil, err // still unknown
}

// mayExist reports whether an order may exist after an error of PlaceOrder: the
// one that was just sent, or an earlier one that makes it a duplicate.
func mayExist(err error) bool {
	var apiErr *nobitex.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case nobitex.CodeDuplicateClientOrderID, nobitex.CodeDuplicateOrder:
			return true
		}
	}
	return errors.Is(err, nobitex.ErrOutcomeUnknown)
}

// findOrder looks through the newest orders of the market, also filled and canceled
// ones. It returns nil if the order is not there.
func findOrder(ctx context.Context, client *nobitex.Client, id string) (*nobitex.Order, error) {
	for page := 1; page <= 3; page++ {
		result, err := client.Orders(ctx, nobitex.OrdersQuery{
			Status: nobitex.OrdersAll, SrcCurrency: "btc", DstCurrency: "usdt", Page: page,
		})
		if err != nil {
			return nil, err
		}
		for _, order := range result.Orders {
			if order.ClientOrderID == id {
				return &order, nil
			}
		}
		if !result.HasNext {
			break
		}
	}
	return nil, nil
}

// TestExamplesFile keeps the functions above and those in EXAMPLES.md the same.
func TestExamplesFile(t *testing.T) {
	doc, err := os.ReadFile("EXAMPLES.md")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("examples_test.go")
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "", source, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, decl := range file.Decls {
		f, ok := decl.(*ast.FuncDecl)
		if !ok || !slices.Contains([]string{"buy", "mayExist", "findOrder"}, f.Name.Name) {
			continue
		}
		found++
		start := f.Pos()
		if f.Doc != nil {
			start = f.Doc.Pos()
		}
		text := source[files.Position(start).Offset:files.Position(f.End()).Offset]
		if !strings.Contains(string(doc), string(text)) {
			t.Errorf("EXAMPLES.md has another version of %s", f.Name.Name)
		}
	}
	if found != 3 {
		t.Errorf("found %d functions, want 3", found)
	}
}

// exchange answers requests in memory, so that nothing leaves the process.
type exchange func(http.ResponseWriter, *http.Request)

func (e exchange) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	e(w, r)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	return w.Result(), nil
}

func TestBuy(t *testing.T) {
	const (
		order = `{"id":5,"type":"buy","execution":"Limit","status":"Active","srcCurrency":"Bitcoin","dstCurrency":"Tether","market":"BTC-USDT",` +
			`"price":"40000","amount":"0.001","matchedAmount":"0","unmatchedAmount":"0.001","partial":false,"clientOrderId":"my-1"}`
		lost = "" // the response does not arrive in time
	)
	refused := func(code string) string { return fmt.Sprintf(`{"status":"failed","code":%q,"message":"m"}`, code) }
	for _, tt := range []struct {
		name    string
		replies []string // to the calls of buy, one after the other
		visible int      // the search that finds the order first, or 0
		found   bool     // whether the last call returns the order
		unknown bool     // whether its error matches ErrOutcomeUnknown
		lists   int
	}{
		{"placed", []string{`{"status":"ok","order":` + order + `}`}, 0, true, false, 0},
		{"refused", []string{refused("SmallOrder")}, 0, false, false, 0},
		{"lost, but placed", []string{lost}, 1, true, false, 1},
		{"lost, and appears late", []string{lost}, 3, true, false, 3},
		{"lost for good", []string{lost}, 0, false, true, 3},
		{"sent again, the first one is open", []string{lost, refused("DuplicateClientOrderId")}, 4, true, false, 4},
		{"sent again within 10 seconds", []string{lost, refused("DuplicateOrder")}, 5, true, false, 5},
		{"duplicate that is not in the list", []string{refused("DuplicateOrder")}, 0, false, false, 3},
	} {
		synctest.Test(t, func(t *testing.T) {
			placed, lists := 0, 0
			client, err := nobitex.NewClient(nobitex.Options{Token: "t", HTTPClient: &http.Client{Transport: exchange(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/market/orders/add" {
					body, _ := io.ReadAll(r.Body)
					if !strings.Contains(string(body), `"clientOrderId":"my-1"`) {
						t.Errorf("%s: sent %s", tt.name, body)
					}
					reply := tt.replies[placed]
					placed++
					if reply == lost {
						<-r.Context().Done()
					}
					_, _ = io.WriteString(w, reply)
					return
				}
				lists++
				if q := r.URL.Query(); r.URL.Path != "/market/orders/list" || q.Get("status") != "all" || q.Get("srcCurrency") != "btc" {
					t.Errorf("%s: requested %s", tt.name, r.URL)
				}
				visible := ""
				if tt.visible > 0 && lists >= tt.visible {
					visible = order
				}
				_, _ = fmt.Fprintf(w, `{"status":"ok","orders":[%s],"hasNext":false}`, visible)
			})}})
			if err != nil {
				t.Fatal(err)
			}
			var got *nobitex.Order
			for range tt.replies {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				got, err = buy(ctx, client, "my-1")
				cancel()
			}
			if (got != nil) != tt.found || (err == nil) != tt.found || errors.Is(err, nobitex.ErrOutcomeUnknown) != tt.unknown {
				t.Errorf("%s: got %+v, %v", tt.name, got, err)
			}
			if placed != len(tt.replies) || lists != tt.lists {
				t.Errorf("%s: %d orders and %d searches", tt.name, placed, lists)
			}
		})
	}
}
