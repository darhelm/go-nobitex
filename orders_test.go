package nobitex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// Every order test talks to a local server. See TestMain and guard.

// Bodies in this file are the examples of the API docs unless a test says otherwise.
const (
	placedOrder = `{"id":25,"type":"buy","execution":"Limit","tradeType":"Spot","market":"BTC-RLS","srcCurrency":"Bitcoin","dstCurrency":"﷼",
		"price":"520000000","amount":"0.6","totalPrice":"0","totalOrderPrice":"312000000","matchedAmount":"0","unmatchedAmount":"0.6","status":"Active",
		"partial":false,"fee":"0","created_at":"2018-11-28T11:36:13.592827+00:00","averagePrice":"0","clientOrderId":"order1"}`
	ocoFirst = `{"id":27,"type":"buy","execution":"Limit","tradeType":"Spot","market":"BTC-USDT","srcCurrency":"Bitcoin","dstCurrency":"Tether",
		"price":"42390","amount":"0.01","totalPrice":"0","totalOrderPrice":"423.9","matchedAmount":"0","unmatchedAmount":"0.01","status":"Active",
		"partial":false,"fee":"0","created_at":"2022-04-10T10:12:38.402795+00:00","averagePrice":"0","pairId":28,"clientOrderId":"order1"}`
	ocoSecond = `{"id":28,"type":"buy","execution":"StopLimit","tradeType":"Spot","market":"BTC-USDT","srcCurrency":"Bitcoin","dstCurrency":"Tether",
		"price":"42715","amount":"0.01","param1":"42700","totalPrice":"0","totalOrderPrice":"427.15","matchedAmount":"0","unmatchedAmount":"0.01",
		"status":"Inactive","partial":false,"fee":"0","created_at":"2022-04-10T10:12:38.402795+00:00","averagePrice":"0","pairId":27,"clientOrderId":null}`
	canceledOrder = `{"amount":"60","averagePrice":"0","clientOrderId":null,"created_at":"2025-10-28T09:25:17.774332+00:00","dstCurrency":"﷼",
		"execution":"Market","fee":"0","id":5684,"market":"USDT-RLS","matchedAmount":"0","partial":false,"price":"market","srcCurrency":"Tether",
		"status":"Canceled","totalOrderPrice":"2550000","totalPrice":"0","tradeType":"Spot","type":"sell","unmatchedAmount":"60"}`
	listedOrder = `{"id":173546223,"type":"sell","execution":"Limit","tradeType":"Spot","market":"BTC-USDT","srcCurrency":"Bitcoin","dstCurrency":"Tether",
		"price":"9750.01","amount":"0.0123","totalPrice":"9.75001","totalOrderPrice":"119.925123","matchedAmount":"0.001","unmatchedAmount":"0.0113",
		"status":"Active","partial":true,"fee":"0.00975001","created_at":"2020-07-15T11:32:38.326809+00:00","averagePrice":"9750.01","clientOrderId":"order1",
		"strategyId":42,"exitOrders":[{"price":"48000","stopPrice":"49500","stopLimitPrice":null,"clientOrderId":"exit-order-1","status":"failed","orderId":null,"reason":"OverValueOrder"}],
		"trades":[{"id":123412,"timestamp":"2020-07-15T11:33:00+00:00","price":"9750.01","amount":"0.001","total":"9.75001","fee":"0.00975001"}]}`
)

func date(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return at.UTC()
}

var limitBuy = OrderRequest{Side: SideBuy, Type: OrderTypeLimit, SrcCurrency: "btc", DstCurrency: "rls", Amount: "0.6", Price: "520000000"}

func TestPlaceOrder(t *testing.T) {
	tests := []struct {
		name string
		edit func(r *OrderRequest)
		body string
	}{
		{"limit", func(r *OrderRequest) { r.ClientOrderID = "order1" },
			`{"type":"buy","execution":"limit","srcCurrency":"btc","dstCurrency":"rls","amount":"0.6","price":"520000000","clientOrderId":"order1"}`},
		{"market", func(r *OrderRequest) { r.Type, r.Price = OrderTypeMarket, "" },
			`{"type":"buy","execution":"market","srcCurrency":"btc","dstCurrency":"rls","amount":"0.6"}`},
		{"market with a price limit", func(r *OrderRequest) { r.Type = OrderTypeMarket },
			`{"type":"buy","execution":"market","srcCurrency":"btc","dstCurrency":"rls","amount":"0.6","price":"520000000"}`},
		{"stop market", func(r *OrderRequest) {
			r.Side, r.Type, r.Price, r.StopPrice = SideSell, OrderTypeStopMarket, "", "47500"
		},
			`{"type":"sell","execution":"stop_market","srcCurrency":"btc","dstCurrency":"rls","amount":"0.6","stopPrice":"47500"}`},
		{"stop limit", func(r *OrderRequest) { r.Type, r.StopPrice = OrderTypeStopLimit, "47500" },
			`{"type":"buy","execution":"stop_limit","srcCurrency":"btc","dstCurrency":"rls","amount":"0.6","price":"520000000","stopPrice":"47500"}`},
		{"small amount and no duplicate check", func(r *OrderRequest) { r.Amount, r.AllowDuplicate = "0.00000001", true },
			`{"type":"buy","execution":"limit","srcCurrency":"btc","dstCurrency":"rls","amount":"0.00000001","price":"520000000","pro":true}`},
		{"large values", func(r *OrderRequest) { r.Amount, r.Price = "13144015921", "123456789012345678901234567890.10" },
			`{"type":"buy","execution":"limit","srcCurrency":"btc","dstCurrency":"rls","amount":"13144015921","price":"123456789012345678901234567890.10"}`},
		{"take profit and stop loss", func(r *OrderRequest) {
			r.ExitOrder = &ExitOrder{Price: "540000000", StopPrice: "511000000", StopLimitPrice: "510000000", ClientOrderID: "exit-1"}
		},
			`{"type":"buy","execution":"limit","srcCurrency":"btc","dstCurrency":"rls","amount":"0.6","price":"520000000",` +
				`"exitOrders":[{"price":"540000000","stopPrice":"511000000","stopLimitPrice":"510000000","clientOrderId":"exit-1"}]}`},
		{"take profit", func(r *OrderRequest) { r.ExitOrder = &ExitOrder{Price: "540000000"} },
			`{"type":"buy","execution":"limit","srcCurrency":"btc","dstCurrency":"rls","amount":"0.6","price":"520000000","exitOrders":[{"price":"540000000"}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, srv := servePrivate(t, `{"status":"ok","order":`+placedOrder+`}`)
			r := limitBuy
			tt.edit(&r)
			order, err := c.PlaceOrder(t.Context(), r)
			if err != nil {
				t.Fatal(err)
			}
			got := srv.last(t)
			got.check(t, "POST", "/market/orders/add", tt.body)
			if err := verifySignature(got); err != nil {
				t.Error(err)
			}
			equal(t, *order, Order{
				ID: 25, ClientOrderID: "order1", Symbol: "BTCIRT", Side: SideBuy, Type: OrderTypeLimit, TradeType: TradeTypeSpot, Status: OrderStatusActive,
				Price: "520000000", Amount: "0.6", MatchedAmount: "0", UnmatchedAmount: "0.6", AveragePrice: "0", TotalPrice: "0", TotalOrderPrice: "312000000", Fee: "0",
				CreatedAt: date(t, "2018-11-28T11:36:13.592827Z"),
			})
		})
	}
}

func TestPlaceOCO(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok","orders":[`+ocoFirst+`,`+ocoSecond+`]}`)
	request := OCORequest{
		Side: SideBuy, SrcCurrency: "btc", DstCurrency: "usdt", Amount: "0.01",
		Price: "42390", StopPrice: "42700", StopLimitPrice: "42715", ClientOrderID: "order1",
	}
	orders, err := c.PlaceOCO(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "POST", "/market/orders/add",
		`{"type":"buy","srcCurrency":"btc","dstCurrency":"usdt","amount":"0.01","mode":"oco","price":"42390","stopPrice":"42700","stopLimitPrice":"42715","clientOrderId":"order1"}`)
	if len(orders) != 2 || orders[0].ID != 27 || orders[0].PairID != 28 {
		t.Fatalf("got %+v", orders)
	}
	equal(t, orders[1], Order{
		ID: 28, Symbol: "BTCUSDT", Side: SideBuy, Type: OrderTypeStopLimit, TradeType: TradeTypeSpot, Status: OrderStatusInactive,
		Price: "42715", StopPrice: "42700", Amount: "0.01", MatchedAmount: "0", UnmatchedAmount: "0.01", AveragePrice: "0", TotalPrice: "0", TotalOrderPrice: "427.15", Fee: "0",
		PairID: 27, CreatedAt: date(t, "2022-04-10T10:12:38.402795Z"),
	})

	for name, edit := range map[string]func(*OCORequest){
		"no price":            func(r *OCORequest) { r.Price = "" },
		"no stop price":       func(r *OCORequest) { r.StopPrice = "" },
		"no stop limit price": func(r *OCORequest) { r.StopLimitPrice = "" },
		"no amount":           func(r *OCORequest) { r.Amount = "" },
		"no side":             func(r *OCORequest) { r.Side = "" },
		"no currency":         func(r *OCORequest) { r.SrcCurrency = "" },
		"bad client order id": func(r *OCORequest) { r.ClientOrderID = "a_b" },
	} {
		bad := request
		edit(&bad)
		if _, err := c.PlaceOCO(t.Context(), bad); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if srv.count() != 1 {
		t.Errorf("%d requests, want 1", srv.count())
	}
}

func TestReplaceOrder(t *testing.T) {
	newer := strings.NewReplacer(`"id":25`, `"id":26`, `520000000`, `521000000`, `order1`, `order2`).Replace(placedOrder)
	c, srv := servePrivate(t, `{"status":"ok","canceledOrder":`+strings.Replace(placedOrder, "Active", "Canceled", 1)+`,"order":`+newer+`}`)
	request := limitBuy
	request.Price, request.ClientOrderID = "521000000", "order2"
	result, err := c.ReplaceOrder(t.Context(), OrderRef{ID: 25}, request)
	if err != nil {
		t.Fatal(err)
	}
	const rest = `"type":"buy","execution":"limit","srcCurrency":"btc","dstCurrency":"rls","amount":"0.6","price":"521000000","clientOrderId":"order2"}`
	srv.last(t).check(t, "POST", "/market/orders/replace", `{"cancelOrderId":25,`+rest)
	if result.Canceled.ID != 25 || result.Canceled.Status != OrderStatusCanceled || result.Placed.ID != 26 || result.Placed.Price != "521000000" {
		t.Errorf("got %+v", result)
	}

	if _, err := c.ReplaceOrder(t.Context(), OrderRef{ClientOrderID: "order1"}, request); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "POST", "/market/orders/replace", `{"cancelClientOrderId":"order1",`+rest)
}

func TestEditExitOrder(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok","order":`+placedOrder+`}`)
	if _, err := c.EditExitOrder(t.Context(), 25, &ExitOrder{StopPrice: "49500", StopLimitPrice: "49600"}); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "POST", "/market/orders/edit-exit-orders", `{"id":25,"exitOrders":[{"stopPrice":"49500","stopLimitPrice":"49600"}]}`)
	order, err := c.EditExitOrder(t.Context(), 25, nil)
	if err != nil || order.ID != 25 {
		t.Fatalf("got %+v, %v", order, err)
	}
	srv.last(t).check(t, "POST", "/market/orders/edit-exit-orders", `{"id":25,"exitOrders":[]}`)
}

func TestCancelOrder(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok","updatedStatus":"Canceled","order":`+canceledOrder+`}`)
	order, err := c.CancelOrder(t.Context(), OrderRef{ID: 5684})
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "POST", "/market/orders/update-status", `{"order":5684,"status":"canceled"}`)
	equal(t, *order, Order{
		ID: 5684, Symbol: "USDTIRT", Side: SideSell, Type: OrderTypeMarket, TradeType: TradeTypeSpot, Status: OrderStatusCanceled,
		Amount: "60", MatchedAmount: "0", UnmatchedAmount: "60", AveragePrice: "0", TotalPrice: "0", TotalOrderPrice: "2550000", Fee: "0",
		CreatedAt: date(t, "2025-10-28T09:25:17.774332Z"),
	})
	if _, err := c.CancelOrder(t.Context(), OrderRef{ClientOrderID: "order1"}); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "POST", "/market/orders/update-status", `{"clientOrderId":"order1","status":"canceled"}`)
}

func TestCancelThatWasNotAppliedIsAnError(t *testing.T) {
	c, _ := servePrivate(t, `{"status":"failed","updatedStatus":"Done","order":`+strings.Replace(canceledOrder, "Canceled", "Done", 1)+`}`)
	order, err := c.CancelOrder(t.Context(), OrderRef{ID: 5684})
	if got := wantAPIError(t, err, 200, ""); order != nil || got.Message != "order status is Done" {
		t.Errorf("got %+v, %v", order, err)
	}
}

func TestCancelOrders(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok"}`)
	for _, tt := range []struct {
		request CancelOrdersRequest
		body    string
	}{
		{CancelOrdersRequest{SrcCurrency: "btc", DstCurrency: "rls", Type: OrderTypeLimit, TradeType: TradeTypeSpot, OlderThan: 144 * time.Minute},
			`{"hours":2.4,"execution":"limit","tradeType":"spot","srcCurrency":"btc","dstCurrency":"rls"}`},
		{CancelOrdersRequest{OlderThan: time.Second}, `{"hours":0.0002777777777777778}`},
		{CancelOrdersRequest{All: true}, `{}`},
	} {
		if err := c.CancelOrders(t.Context(), tt.request); err != nil {
			t.Fatal(err)
		}
		srv.last(t).check(t, "POST", "/market/orders/cancel-old", tt.body)
	}
	sent := srv.count()
	for name, bad := range map[string]CancelOrdersRequest{
		"nothing selected": {},
		"all with filter":  {All: true, SrcCurrency: "btc"},
		"negative age":     {OlderThan: -time.Hour},
		"tiny age":         {OlderThan: time.Nanosecond},
		"unknown type":     {Type: "Limit"},
		"unknown trade":    {TradeType: "credit"},
	} {
		if err := c.CancelOrders(t.Context(), bad); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if srv.count() != sent {
		t.Error("an invalid request was sent")
	}
}

func TestOrder(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok","order":`+listedOrder+`}`)
	order, err := c.Order(t.Context(), OrderRef{ID: 173546223})
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "POST", "/market/orders/status", `{"id":173546223}`)
	equal(t, *order, Order{
		ID: 173546223, ClientOrderID: "order1", Symbol: "BTCUSDT", Side: SideSell, Type: OrderTypeLimit, TradeType: TradeTypeSpot, Status: OrderStatusActive,
		Price: "9750.01", Amount: "0.0123", MatchedAmount: "0.001", UnmatchedAmount: "0.0113", AveragePrice: "9750.01",
		TotalPrice: "9.75001", TotalOrderPrice: "119.925123", Fee: "0.00975001", Partial: true, StrategyID: 42,
		CreatedAt:  date(t, "2020-07-15T11:32:38.326809Z"),
		ExitOrders: []ExitOrderState{{ExitOrder: ExitOrder{Price: "48000", StopPrice: "49500", ClientOrderID: "exit-order-1"}, Status: "failed", Reason: "OverValueOrder"}},
		Trades:     []OrderTrade{{ID: 123412, Time: date(t, "2020-07-15T11:33:00Z"), Price: "9750.01", Amount: "0.001", Total: "9.75001", Fee: "0.00975001"}},
	})
	if _, err := c.Order(t.Context(), OrderRef{ClientOrderID: "order1"}); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "POST", "/market/orders/status", `{"clientOrderId":"order1"}`)
}

func TestOrders(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok","orders":[`+listedOrder+`,`+canceledOrder+`],"hasNext":true}`)
	page, err := c.Orders(t.Context(), OrdersQuery{})
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/market/orders/list?details=2&status=all", "")
	if !page.HasNext || len(page.Orders) != 2 || page.Orders[0].ID != 173546223 || page.Orders[1].Status != OrderStatusCanceled {
		t.Errorf("got %+v", page)
	}

	if _, err := c.Orders(t.Context(), OrdersQuery{
		Status: OrdersClosed, Side: SideBuy, Type: OrderTypeStopLimit, TradeType: TradeTypeMargin, SrcCurrency: "btc", DstCurrency: "usdt",
		StrategyID: 42, SortBy: "-created_at", Page: 2, PageSize: 50, WithTrades: true,
	}); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/market/orders/list?details=2&dstCurrency=usdt&execution=stop_limit&includeTrades=true&order=-created_at&page=2&pageSize=50"+
		"&srcCurrency=btc&status=close&strategyId=42&tradeType=margin&type=buy", "")

	if _, err := c.OpenOrders(t.Context(), OrdersQuery{FromID: 100, SrcCurrency: "btc"}); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/market/orders/list?details=2&fromId=100&srcCurrency=btc&status=open", "")
}

func TestEmptyOrders(t *testing.T) {
	c, _ := servePrivate(t, `{"status":"ok","orders":[],"hasNext":false}`)
	page, err := c.OpenOrders(t.Context(), OrdersQuery{})
	if err != nil || page.Orders == nil || len(page.Orders) != 0 || page.HasNext {
		t.Errorf("got %+v, %v", page, err)
	}
}

func TestMyTrades(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok","trades":[
		{"id":123412,"orderId":1231222,"srcCurrency":"Tether","dstCurrency":"﷼","market":"USDT-RLS","timestamp":"2022-07-05T09:57:38.560820+00:00",
		 "type":"sell","price":"316800","amount":"57.3605","total":"18171806.4","fee":"27257.7096"},
		{"id":123413,"orderId":null,"market":"USDT-RLS","timestamp":"2022-07-05T09:57:39+00:00","type":"buy","price":"1","amount":"1","total":"1","fee":"0"}],"hasNext":true}`)
	page, err := c.MyTrades(t.Context(), TradesQuery{})
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/market/trades/list", "")
	if !page.HasNext || len(page.Trades) != 2 || page.Trades[1].OrderID != 0 {
		t.Fatalf("got %+v", page)
	}
	equal(t, page.Trades[0], MyTrade{
		ID: 123412, OrderID: 1231222, Symbol: "USDTIRT", Side: SideSell, Price: "316800", Amount: "57.3605", Total: "18171806.4", Fee: "27257.7096",
		Time: date(t, "2022-07-05T09:57:38.56082Z"),
	})

	if _, err := c.MyTrades(t.Context(), TradesQuery{
		SrcCurrency: "usdt", DstCurrency: "rls", Side: SideSell, OldestFirst: true, FromID: 10023, Page: 3, PageSize: 500,
	}); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "GET", "/market/trades/list?dstCurrency=rls&fromId=10023&page=3&pageSize=500&srcCurrency=usdt&tradeOrder=asc&tradeType=sell", "")
}

func TestInvalidOrdersAreNotSent(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok"}`)
	ctx := t.Context()
	place := func(edit func(r *OrderRequest)) func() error {
		return func() error {
			r := limitBuy
			edit(&r)
			_, err := c.PlaceOrder(ctx, r)
			return err
		}
	}
	cases := map[string]func() error{
		"no source currency":        place(func(r *OrderRequest) { r.SrcCurrency = "" }),
		"no quote currency":         place(func(r *OrderRequest) { r.DstCurrency = "" }),
		"no side":                   place(func(r *OrderRequest) { r.Side = "" }),
		"unknown side":              place(func(r *OrderRequest) { r.Side = "Buy" }),
		"no type":                   place(func(r *OrderRequest) { r.Type = "" }),
		"unknown type":              place(func(r *OrderRequest) { r.Type = "oco" }),
		"no amount":                 place(func(r *OrderRequest) { r.Amount = "" }),
		"limit without price":       place(func(r *OrderRequest) { r.Price = "" }),
		"limit with stop price":     place(func(r *OrderRequest) { r.StopPrice = "1" }),
		"market with stop price":    place(func(r *OrderRequest) { r.Type, r.StopPrice = OrderTypeMarket, "1" }),
		"stop without stop price":   place(func(r *OrderRequest) { r.Type = OrderTypeStopLimit }),
		"stop limit without price":  place(func(r *OrderRequest) { r.Type, r.Price, r.StopPrice = OrderTypeStopLimit, "", "1" }),
		"client id too long":        place(func(r *OrderRequest) { r.ClientOrderID = strings.Repeat("a", 33) }),
		"client id with underscore": place(func(r *OrderRequest) { r.ClientOrderID = "a_b" }),
		"exit order on market":      place(func(r *OrderRequest) { r.Type, r.ExitOrder = OrderTypeMarket, &ExitOrder{Price: "1"} }),
		"empty exit order":          place(func(r *OrderRequest) { r.ExitOrder = &ExitOrder{} }),
		"half a stop loss":          place(func(r *OrderRequest) { r.ExitOrder = &ExitOrder{StopPrice: "1"} }),
		"bad exit price":            place(func(r *OrderRequest) { r.ExitOrder = &ExitOrder{Price: "x"} }),
		"exit edit without id":      func() error { _, err := c.EditExitOrder(ctx, 0, nil); return err },
		"replace without id":        func() error { _, err := c.ReplaceOrder(ctx, OrderRef{}, limitBuy); return err },
		"replace, bad order":        func() error { _, err := c.ReplaceOrder(ctx, OrderRef{ID: 1}, OrderRequest{}); return err },
		"cancel without id":         func() error { _, err := c.CancelOrder(ctx, OrderRef{}); return err },
		"cancel with both ids":      func() error { _, err := c.CancelOrder(ctx, OrderRef{ID: 1, ClientOrderID: "a"}); return err },
		"cancel negative id":        func() error { _, err := c.CancelOrder(ctx, OrderRef{ID: -1}); return err },
		"order without id":          func() error { _, err := c.Order(ctx, OrderRef{}); return err },
		"page with from id":         func() error { _, err := c.Orders(ctx, OrdersQuery{Page: 2, FromID: 5}); return err },
		"negative page":             func() error { _, err := c.Orders(ctx, OrdersQuery{Page: -2}); return err },
		"open orders, other status": func() error { _, err := c.OpenOrders(ctx, OrdersQuery{Status: OrdersDone}); return err },
		"orders, unknown side":      func() error { _, err := c.Orders(ctx, OrdersQuery{Side: "BUY"}); return err },
		"trades of half a market":   func() error { _, err := c.MyTrades(ctx, TradesQuery{SrcCurrency: "btc"}); return err },
		"trades, unknown side":      func() error { _, err := c.MyTrades(ctx, TradesQuery{Side: "spot"}); return err },
		"trades, negative page":     func() error { _, err := c.MyTrades(ctx, TradesQuery{PageSize: -1}); return err },
	}
	for _, amount := range []string{"0", "0.000", "-1", "+1", "1e-8", "1,5", " 1", ".5", "1.", "NaN", "0x1", "۱"} {
		cases["amount "+amount] = place(func(r *OrderRequest) { r.Amount = amount })
		cases["price "+amount] = place(func(r *OrderRequest) { r.Price = amount })
	}
	for name, call := range cases {
		if err := call(); err == nil || !strings.HasPrefix(err.Error(), "nobitex: ") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if srv.count() != 0 {
		t.Errorf("%d requests were sent", srv.count())
	}
}

// writes has one call for every method that changes something.
var writes = map[string]func(context.Context, *Client) error{
	"PlaceOrder": func(ctx context.Context, c *Client) error { _, err := c.PlaceOrder(ctx, limitBuy); return err },
	"PlaceOCO": func(ctx context.Context, c *Client) error {
		_, err := c.PlaceOCO(ctx, OCORequest{Side: SideSell, SrcCurrency: "btc", DstCurrency: "rls", Amount: "1", Price: "3", StopPrice: "2", StopLimitPrice: "1"})
		return err
	},
	"ReplaceOrder": func(ctx context.Context, c *Client) error {
		_, err := c.ReplaceOrder(ctx, OrderRef{ID: 1}, limitBuy)
		return err
	},
	"EditExitOrder": func(ctx context.Context, c *Client) error { _, err := c.EditExitOrder(ctx, 1, nil); return err },
	"CancelOrder":   func(ctx context.Context, c *Client) error { _, err := c.CancelOrder(ctx, OrderRef{ID: 1}); return err },
	"CancelOrders":  func(ctx context.Context, c *Client) error { return c.CancelOrders(ctx, CancelOrdersRequest{All: true}) },
}

var privateReads = map[string]func(context.Context, *Client) error{
	"Order":              func(ctx context.Context, c *Client) error { _, err := c.Order(ctx, OrderRef{ID: 1}); return err },
	"Orders":             func(ctx context.Context, c *Client) error { _, err := c.Orders(ctx, OrdersQuery{}); return err },
	"OpenOrders":         func(ctx context.Context, c *Client) error { _, err := c.OpenOrders(ctx, OrdersQuery{}); return err },
	"MyTrades":           func(ctx context.Context, c *Client) error { _, err := c.MyTrades(ctx, TradesQuery{}); return err },
	"Balances":           func(ctx context.Context, c *Client) error { _, err := c.Balances(ctx, BalancesQuery{}); return err },
	"Balance":            func(ctx context.Context, c *Client) error { _, err := c.Balance(ctx, "btc"); return err },
	"WebSocketToken":     func(ctx context.Context, c *Client) error { _, err := c.WebSocketToken(ctx); return err },
	"WebSocketAuthParam": func(ctx context.Context, c *Client) error { _, err := c.WebSocketAuthParam(ctx); return err },
}

func TestOutcomeOfAFailedBulkCancel(t *testing.T) {
	for _, tt := range []struct {
		name    string
		status  int
		body    string
		unknown bool
	}{
		// These come before anything is canceled.
		{"parameter", 400, `{"status":"failed","code":"ParseError"}`, false},
		{"market", 200, `{"status":"failed","code":"InvalidMarketPair"}`, false},
		{"not allowed to trade", 200, `{"status":"failed","code":"TradingUnavailable"}`, false},
		{"feature", 200, `{"status":"failed","code":"FeatureUnavailable"}`, false},
		{"unauthorized", 401, ``, false},
		{"forbidden", 403, ``, false},
		{"rate limit", 429, ``, false},
		{"rate limit as a code", 200, `{"status":"failed","code":"TooManyRequests"}`, false},

		// These can come after some orders were canceled.
		{"other code", 200, `{"status":"failed","code":"OrderNotCancellable"}`, true},
		{"no code", 200, `{"status":"failed"}`, true},
		{"bad request without a code", 400, ``, true},
		{"conflict", 409, `{"status":"failed","code":"Conflict"}`, true},
		{"parameter code with a server error", 500, `{"status":"failed","code":"ParseError"}`, true},
		{"timeout of the server", 408, ``, true},
		{"unreadable", 200, `<html>`, true},
	} {
		srv := replies(t, tt.status, tt.body)
		c := newTestClient(t, Options{BaseURL: srv.URL, Token: "t"})
		err := c.CancelOrders(t.Context(), CancelOrdersRequest{All: true})
		if err == nil || errors.Is(err, ErrOutcomeUnknown) != tt.unknown || srv.count() != 1 {
			t.Errorf("%s: unknown = %v, err = %v", tt.name, !tt.unknown, err)
		}
	}

	// Nothing was sent.
	srv := replies(t, 200, `{"status":"ok"}`)
	for name, err := range map[string]error{
		"local check":    newTestClient(t, Options{BaseURL: srv.URL, Token: "t"}).CancelOrders(t.Context(), CancelOrdersRequest{}),
		"no credentials": newTestClient(t, Options{BaseURL: srv.URL}).CancelOrders(t.Context(), CancelOrdersRequest{All: true}),
	} {
		if err == nil || errors.Is(err, ErrOutcomeUnknown) || srv.count() != 0 {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestEndedContextIsNoUnknownOutcome(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	srv := replies(t, 200, `{"status":"ok"}`)
	for name, call := range writes {
		for ctx, want := range map[context.Context]error{canceled: context.Canceled, expired: context.DeadlineExceeded} {
			for _, opts := range []Options{{Token: "t"}, {APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey}, {Username: "u", Password: "p"}} {
				opts.BaseURL = srv.URL
				err := call(ctx, newTestClient(t, opts))
				if !errors.Is(err, want) || errors.Is(err, ErrOutcomeUnknown) || strings.Contains(err.Error(), "taken effect") {
					t.Errorf("%s: err = %v, want %v", name, err, want)
				}
			}
		}
	}
	if srv.count() != 0 {
		t.Errorf("%d requests were sent", srv.count())
	}
}

func TestWritesAreSentOnce(t *testing.T) {
	for name, call := range writes {
		for _, status := range []int{429, 500, 503} {
			srv := replies(t, status, `{}`)
			err := call(t.Context(), newTestClient(t, Options{BaseURL: srv.URL, Token: "t"}))
			wantAPIError(t, err, status, "")
			if srv.count() != 1 {
				t.Errorf("%s: status %d: %d requests, want 1", name, status, srv.count())
			}
		}

		// The answer never comes.
		release := make(chan struct{})
		srv := newRecorder(t, func(http.ResponseWriter, *http.Request, int) { <-release })
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		err := call(ctx, newTestClient(t, Options{BaseURL: srv.URL, Token: "t"}))
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrOutcomeUnknown) || srv.count() != 1 {
			t.Errorf("%s: timeout: err = %v after %d requests", name, err, srv.count())
		}
		cancel()
		close(release)

		// The connection breaks.
		srv = newRecorder(t, func(http.ResponseWriter, *http.Request, int) { panic(http.ErrAbortHandler) })
		if err := call(t.Context(), newTestClient(t, Options{BaseURL: srv.URL, Token: "t"})); !errors.Is(err, ErrOutcomeUnknown) || srv.count() != 1 {
			t.Errorf("%s: broken connection: err = %v after %d requests", name, err, srv.count())
		}
	}
}

func TestPrivateReadsAreRetried(t *testing.T) {
	for name, call := range privateReads {
		srv := replies(t, 503, ``)
		wantAPIError(t, call(t.Context(), newTestClient(t, Options{BaseURL: srv.URL, Token: "t"})), 503, "")
		if srv.count() != 3 {
			t.Errorf("%s: %d requests, want 3", name, srv.count())
		}
	}
}

func TestPrivateMethodsNeedCredentials(t *testing.T) {
	srv := replies(t, 200, `{"status":"ok"}`)
	c := newTestClient(t, Options{BaseURL: srv.URL})
	for _, calls := range []map[string]func(context.Context, *Client) error{writes, privateReads} {
		for name, call := range calls {
			if err := call(t.Context(), c); !errors.Is(err, ErrNoCredentials) || !strings.HasPrefix(err.Error(), "nobitex: "+name+": ") {
				t.Errorf("%s: err = %v", name, err)
			}
		}
	}
	if srv.count() != 0 {
		t.Errorf("%d requests were sent", srv.count())
	}
}

func TestDocumentedOrderErrors(t *testing.T) {
	for _, code := range []string{
		"InvalidOrderPrice", "BadPrice", "PriceConditionFailed", "OverValueOrder", "SmallOrder", "DuplicateOrder", "InvalidMarketPair",
		"MarketClosed", "TradingUnavailable", "FeatureUnavailable", "DuplicateClientOrderId", "OrderNotFound", "OrderNotCancellable",
	} {
		for _, status := range []int{200, 400, 422} {
			srv := replies(t, status, `{"status":"failed","code":"`+code+`","message":"m","clientOrderId":"order1"}`)
			for name, call := range writes {
				err := call(t.Context(), newTestClient(t, Options{BaseURL: srv.URL, Token: "t"}))
				wantAPIError(t, err, status, code)
				if errors.Is(err, ErrOutcomeUnknown) && name != "CancelOrders" { // see TestOutcomeOfAFailedBulkCancel
					t.Errorf("%s: %s is a refusal, err = %v", name, code, err)
				}
				if errors.Is(err, ErrNotFound) != (code == "OrderNotFound") {
					t.Errorf("%s: %s: errors.Is(err, ErrNotFound) = %v", name, code, errors.Is(err, ErrNotFound))
				}
			}
		}
	}
}

func TestUnreadableAnswerToWriteIsNotARejection(t *testing.T) {
	bodies := []string{
		``, `<html>`, `{"status":"ok","order":`, `null`, `[]`,
		`{"status":"ok"}`, `{"status":"ok","order":null}`, `{"status":"ok","orders":[]}`,
		`{"status":"ok","order":` + strings.Replace(placedOrder, `"id":25,`, ``, 1) + `}`,
		`{"status":"ok","order":` + strings.Replace(placedOrder, `"0.6"`, `"abc"`, 1) + `}`,
		`{"status":"ok","order":` + strings.Replace(placedOrder, `BTC-RLS`, `BTC`, 1) + `}`,
	}
	for name, call := range writes {
		for _, body := range bodies {
			if name == "CancelOrders" && (strings.HasPrefix(body, `{"status":"ok"`) && json.Valid([]byte(body))) {
				continue // it only needs the status
			}
			srv := replies(t, 200, body)
			err := call(t.Context(), newTestClient(t, Options{BaseURL: srv.URL, Token: "t"}))
			var (
				decodeErr *DecodeError
				apiErr    *APIError
			)
			if !errors.As(err, &decodeErr) || errors.As(err, &apiErr) || !errors.Is(err, ErrOutcomeUnknown) {
				t.Errorf("%s: %s: err = %v, want a *DecodeError", name, body, err)
				continue
			}
			if string(decodeErr.Body) != body || srv.count() != 1 {
				t.Errorf("%s: %s: err = %v, body = %s, %d requests", name, body, err, decodeErr.Body, srv.count())
			}
		}
	}
}

func TestUnreadableListsAreErrors(t *testing.T) {
	replace := func(old, new string) string {
		if !strings.Contains(listedOrder, old) {
			t.Fatalf("%s is not in the order", old)
		}
		return `{"status":"ok","order":` + strings.Replace(listedOrder, old, new, 1) + `,"hasNext":false,"orders":[` + strings.Replace(listedOrder, old, new, 1) + `]}`
	}
	trade := `{"id":1,"orderId":2,"market":"USDT-RLS","timestamp":"2022-07-05T09:57:38+00:00","type":"sell","price":"1","amount":"2","total":"2","fee":"0"}`
	bodies := map[string][]string{
		"Orders": {`{"status":"ok","orders":null}`, `{"status":"ok","orders":{}}`, replace(`"amount":"0.0123"`, `"amount":null`),
			replace(`"price":"9750.01"`, `"price":""`), replace(`"id":173546223,`, ``), replace(`"type":"sell"`, `"type":"hold"`),
			replace(`"status":"Active",`, ``), replace(`"price":"9750.01",`, ``), replace(`"matchedAmount":"0.001",`, ``),
			replace(`"unmatchedAmount":"0.0113",`, ``), replace(`"partial":true,`, ``), replace(`"id":123412,`, ``)},
		"MyTrades": {`{"status":"ok","trades":null,"hasNext":false}`, `{"status":"ok","trades":[{}],"hasNext":false}`,
			`{"status":"ok","hasNext":false,"trades":[` + strings.Replace(trade, `"1"`, `"x"`, 1) + `]}`,
			`{"status":"ok","hasNext":false,"trades":[` + strings.Replace(trade, `"price":"1",`, ``, 1) + `]}`,
			`{"status":"ok","hasNext":false,"trades":[` + strings.Replace(trade, `"id":1,`, ``, 1) + `]}`,
			`{"status":"ok","trades":[]}`},
		"Balances":           {`{"status":"ok","wallets":null}`, `{"status":"ok","wallets":[{"id":1}]}`, `{"status":"ok","wallets":[{"id":1,"currency":"btc","balance":"x"}]}`},
		"Balance":            {`{"status":"ok","balance":null}`, `{"status":"ok","balance":""}`},
		"WebSocketToken":     {`{"status":"ok","token":""}`},
		"WebSocketAuthParam": {`{"status":"ok","profile":{}}`},
	}
	bodies["Order"] = bodies["Orders"][2:]
	bodies["Orders"] = append(bodies["Orders"], `{"status":"ok","orders":[]}`) // are there more pages?
	bodies["OpenOrders"] = bodies["Orders"]
	for name, call := range privateReads {
		for _, body := range append(slices.Clone(bodies[name]), `{"status":"ok"}`, `null`, `[]`, ``) {
			c, _ := servePrivate(t, body)
			err := call(t.Context(), c)
			var decodeErr *DecodeError
			if !errors.As(err, &decodeErr) || strings.Contains(err.Error(), "taken effect") {
				t.Errorf("%s: %s: err = %v, want a *DecodeError", name, body, err)
			}
		}
	}
}

func TestOddTimesDoNotHideOrders(t *testing.T) {
	for _, odd := range []string{`"yesterday"`, `null`, `1797897709`, `{}`} {
		order := strings.Replace(listedOrder, `"2020-07-15T11:32:38.326809+00:00"`, odd, 1)
		c, _ := servePrivate(t, `{"status":"ok","orders":[`+order+`,`+placedOrder+`],"hasNext":false}`)
		page, err := c.Orders(t.Context(), OrdersQuery{})
		if err != nil || len(page.Orders) != 2 || page.Orders[0].ID != 173546223 || !page.Orders[0].CreatedAt.IsZero() || page.Orders[1].CreatedAt.IsZero() {
			t.Errorf("%s: got %+v, %v", odd, page, err)
		}
	}
}

func TestLoginClientPlacesOrder(t *testing.T) {
	srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		if r.URL.Path == "/auth/login/" {
			_, _ = io.WriteString(w, `{"status":"success","key":"k1","expiresIn":14400}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ok","order":`+placedOrder+`}`)
	})
	c := newTestClient(t, Options{BaseURL: srv.URL, Username: "u", Password: "p"})
	if _, err := c.PlaceOrder(t.Context(), limitBuy); err != nil {
		t.Fatal(err)
	}
	if got := srv.last(t); srv.count() != 2 || got.Target != "/market/orders/add" || got.Header.Get("Authorization") != "Token k1" {
		t.Errorf("%d requests, last %+v", srv.count(), got)
	}
}
