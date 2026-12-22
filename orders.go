package nobitex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/darhelm/go-nobitex/internal/wire"
)

// Order is an order of the user. Values are in the quote currency, except the
// amounts and the fee.
type Order struct {
	ID            int64
	ClientOrderID string // empty if none was set
	Symbol        string // such as "BTCIRT"
	Side          string // SideBuy or SideSell
	Type          string // OrderTypeLimit, ...
	TradeType     string // TradeTypeSpot, ...
	Status        string // OrderStatusActive, ...

	Price     string // empty for market orders without a price limit
	StopPrice string // empty unless it is a stop order

	Amount          string
	MatchedAmount   string
	UnmatchedAmount string
	AveragePrice    string // of the matched amount
	TotalPrice      string // value of the matched amount
	TotalOrderPrice string // value of the whole order
	Fee             string // so far; a buy pays it in the source currency, a sell in the quote currency
	Partial         bool   // filled in part

	PairID     int64     // the other order of an OCO pair, or 0
	StrategyID int64     // of the exit orders, or 0
	CreatedAt  time.Time // zero if Nobitex sent no readable time
	ExitOrders []ExitOrderState

	// Trades is only set by Orders and OpenOrders with WithTrades.
	Trades []OrderTrade
}

// OrderTrade is a trade of an order.
type OrderTrade struct {
	ID     int64
	Time   time.Time
	Price  string
	Amount string
	Total  string
	Fee    string // for a buy in the source currency, for a sell in the quote currency
}

// MyTrade is a trade of the user.
type MyTrade struct {
	ID      int64
	OrderID int64 // 0 if Nobitex did not send it
	Symbol  string
	Side    string // SideBuy or SideSell
	Price   string
	Amount  string
	Total   string
	Fee     string // for a buy in the source currency, for a sell in the quote currency
	Time    time.Time
}

// OrderPage is one page of orders.
type OrderPage struct {
	Orders  []Order
	HasNext bool
}

// TradePage is one page of trades.
type TradePage struct {
	Trades  []MyTrade
	HasNext bool
}

// OrderRequest is a new order. Amounts and prices are plain decimals, such as
// "0.001", and are sent digit for digit.
type OrderRequest struct {
	SrcCurrency string // such as "btc"
	DstCurrency string // such as "rls"
	Side        string // SideBuy or SideSell
	Type        string // OrderTypeLimit, ...
	Amount      string // in SrcCurrency

	// Price is in DstCurrency, which is rial and not toman for "rls". It is
	// required for limit and stop limit orders. For other types it is optional,
	// and Nobitex advises to set it, to limit how far the price can move.
	Price string

	// StopPrice is required for stop orders, and only allowed for them.
	StopPrice string

	// ClientOrderID is your own id: up to 32 letters, digits and dashes, unique
	// among your open orders. Use a new one for every order, so that you can find
	// the order after an ErrOutcomeUnknown. See PlaceOrder.
	ClientOrderID string

	// AllowDuplicate turns off the check that rejects an equal order within 10
	// seconds. Use it with ClientOrderID.
	AllowDuplicate bool

	// ExitOrder is placed when a limit order is filled. Optional.
	ExitOrder *ExitOrder
}

// ExitOrder closes a position: at a profit with Price, at a loss with StopPrice
// and StopLimitPrice, or with all three at whichever comes first.
type ExitOrder struct {
	Price          string `json:"price,omitempty"`
	StopPrice      string `json:"stopPrice,omitempty"`
	StopLimitPrice string `json:"stopLimitPrice,omitempty"`
	ClientOrderID  string `json:"clientOrderId,omitempty"`
}

// ExitOrderState is the exit order of an existing order.
type ExitOrderState struct {
	ExitOrder
	Status  string // "not_triggered", "created" or "failed"
	OrderID int64  // set if created
	Reason  string // set if failed
}

// OCORequest is a pair of orders of which only one is filled: a limit order at
// Price, and a stop limit order at StopLimitPrice that starts at StopPrice.
type OCORequest struct {
	SrcCurrency    string
	DstCurrency    string
	Side           string
	Amount         string
	Price          string
	StopPrice      string
	StopLimitPrice string
	ClientOrderID  string // of the limit order
	AllowDuplicate bool   // see OrderRequest
}

// OrderRef names an order by one of its ids. Nobitex looks for a ClientOrderID
// among open orders only: an order that is already filled or canceled is "not
// found". That does not mean that it was never placed. See PlaceOrder.
type OrderRef struct {
	ID            int64
	ClientOrderID string
}

// ReplacedOrder is the result of ReplaceOrder.
type ReplacedOrder struct {
	Canceled Order
	Placed   Order
}

// CancelOrdersRequest selects orders to cancel. An order must match all fields
// that are set.
type CancelOrdersRequest struct {
	SrcCurrency string
	DstCurrency string
	Type        string
	TradeType   string // TradeTypeSpot or TradeTypeMargin, both if empty
	OlderThan   time.Duration

	// All cancels every active order, spot and margin. It must be set if no other
	// field is.
	All bool
}

// OrdersQuery filters the orders of the user. The zero value selects all.
type OrdersQuery struct {
	Status      string // OrdersAll (the default), OrdersOpen, OrdersDone or OrdersClosed
	SrcCurrency string
	DstCurrency string
	Side        string
	Type        string
	TradeType   string
	StrategyID  int64

	// FromID selects orders with this id or a higher one. It returns a single page
	// and cannot be used with Page.
	FromID int64

	// SortBy is "id", "created_at" or "price", with a "-" in front for descending.
	SortBy   string
	Page     int // starts at 1
	PageSize int // at most 100, 1000 with FromID, or 50 with WithTrades

	WithTrades bool
}

// TradesQuery filters the trades of the user. Set both currencies or none.
type TradesQuery struct {
	SrcCurrency string
	DstCurrency string
	Side        string
	FromID      int64 // trades with this id or a higher one
	OldestFirst bool
	Page        int // from 1 to 100
	PageSize    int // at most 500, 30 by default
}

var (
	validSides         = []string{SideBuy, SideSell}
	validTypes         = []string{OrderTypeLimit, OrderTypeMarket, OrderTypeStopLimit, OrderTypeStopMarket}
	validClientOrderID = regexp.MustCompile(`^[A-Za-z0-9-]{1,32}$`)
	validDecimal       = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
)

// checkValue accepts an empty value, because that is checked elsewhere.
func checkValue(name, value string, valid []string) error {
	if value != "" && !slices.Contains(valid, value) {
		return fmt.Errorf("%s is %.40q, want one of %q", name, value, valid)
	}
	return nil
}

// checkDecimals checks pairs of a field name and a value. Empty values pass.
func checkDecimals(pairs ...string) error {
	for i := 0; i < len(pairs); i += 2 {
		value := pairs[i+1]
		if value != "" && (!validDecimal.MatchString(value) || strings.Trim(value, "0.") == "") {
			return fmt.Errorf("%s is %.40q, want a positive decimal such as \"0.001\"", pairs[i], value)
		}
	}
	return nil
}

func checkClientOrderID(id string) error {
	if id != "" && !validClientOrderID.MatchString(id) {
		return errors.New("ClientOrderID must have 1 to 32 letters, digits or dashes")
	}
	return nil
}

func (r OrderRef) check() error {
	if r.ID < 0 || (r.ID == 0) == (r.ClientOrderID == "") {
		return errors.New("set either ID or ClientOrderID of the order")
	}
	return checkClientOrderID(r.ClientOrderID)
}

func (e *ExitOrder) check() error {
	if e.Price == "" && e.StopPrice == "" || (e.StopPrice == "") != (e.StopLimitPrice == "") {
		return errors.New("the exit order needs Price, or StopPrice with StopLimitPrice, or all three")
	}
	return errors.Join(
		checkDecimals("exit Price", e.Price, "exit StopPrice", e.StopPrice, "exit StopLimitPrice", e.StopLimitPrice),
		checkClientOrderID(e.ClientOrderID),
	)
}

// wireNewOrder is the body for a new order.
type wireNewOrder struct {
	Side           string      `json:"type"`
	Type           string      `json:"execution,omitempty"`
	SrcCurrency    string      `json:"srcCurrency"`
	DstCurrency    string      `json:"dstCurrency"`
	Amount         string      `json:"amount"`
	Mode           string      `json:"mode,omitempty"`
	Price          string      `json:"price,omitempty"`
	StopPrice      string      `json:"stopPrice,omitempty"`
	StopLimitPrice string      `json:"stopLimitPrice,omitempty"`
	ClientOrderID  string      `json:"clientOrderId,omitempty"`
	Pro            bool        `json:"pro,omitempty"`
	ExitOrders     []ExitOrder `json:"exitOrders,omitempty"`
}

func (w wireNewOrder) check() error {
	if err := wire.Require("SrcCurrency", w.SrcCurrency, "DstCurrency", w.DstCurrency, "Side", w.Side, "Amount", w.Amount); err != nil {
		return err
	}
	return errors.Join(
		checkValue("Side", w.Side, validSides),
		checkDecimals("Amount", w.Amount, "Price", w.Price, "StopPrice", w.StopPrice, "StopLimitPrice", w.StopLimitPrice),
		checkClientOrderID(w.ClientOrderID),
	)
}

func (r OrderRequest) wire() (wireNewOrder, error) {
	w := wireNewOrder{
		Side: r.Side, Type: r.Type, SrcCurrency: r.SrcCurrency, DstCurrency: r.DstCurrency, Amount: r.Amount,
		Price: r.Price, StopPrice: r.StopPrice, ClientOrderID: r.ClientOrderID, Pro: r.AllowDuplicate,
	}
	if err := errors.Join(w.check(), wire.Require("Type", r.Type), checkValue("Type", r.Type, validTypes)); err != nil {
		return w, err
	}
	isLimit := r.Type == OrderTypeLimit || r.Type == OrderTypeStopLimit
	isStop := r.Type == OrderTypeStopLimit || r.Type == OrderTypeStopMarket
	switch {
	case isLimit && r.Price == "":
		return w, fmt.Errorf("a %s order needs Price", r.Type)
	case isStop && r.StopPrice == "":
		return w, fmt.Errorf("a %s order needs StopPrice", r.Type)
	case !isStop && r.StopPrice != "":
		return w, fmt.Errorf("a %s order cannot have StopPrice", r.Type)
	}
	if r.ExitOrder != nil {
		if r.Type != OrderTypeLimit {
			return w, errors.New("only a limit order can have ExitOrder")
		}
		if err := r.ExitOrder.check(); err != nil {
			return w, err
		}
		w.ExitOrders = []ExitOrder{*r.ExitOrder}
	}
	return w, nil
}

type wireOrder struct {
	ID              int64           `json:"id"`
	ClientOrderID   string          `json:"clientOrderId"`
	Market          string          `json:"market"`
	Type            string          `json:"type"`
	Execution       string          `json:"execution"`
	TradeType       string          `json:"tradeType"`
	Status          string          `json:"status"`
	Price           wire.OrderPrice `json:"price"`
	Param1          wire.Decimal    `json:"param1"`
	Amount          wire.Decimal    `json:"amount"`
	MatchedAmount   wire.Decimal    `json:"matchedAmount"`
	UnmatchedAmount wire.Decimal    `json:"unmatchedAmount"`
	AveragePrice    wire.Decimal    `json:"averagePrice"`
	TotalPrice      wire.Decimal    `json:"totalPrice"`
	TotalOrderPrice wire.Decimal    `json:"totalOrderPrice"`
	Fee             wire.Decimal    `json:"fee"`
	Partial         *bool           `json:"partial"`
	PairID          int64           `json:"pairId"`
	StrategyID      int64           `json:"strategyId"`
	CreatedAt       wire.Timestamp  `json:"created_at"`
	ExitOrders      []struct {
		Price          wire.Decimal `json:"price"`
		StopPrice      wire.Decimal `json:"stopPrice"`
		StopLimitPrice wire.Decimal `json:"stopLimitPrice"`
		ClientOrderID  string       `json:"clientOrderId"`
		Status         string       `json:"status"`
		OrderID        int64        `json:"orderId"`
		Reason         string       `json:"reason"`
	} `json:"exitOrders"`
	Trades []struct {
		ID        int64          `json:"id"`
		Timestamp wire.Timestamp `json:"timestamp"`
		Price     wire.Decimal   `json:"price"`
		Amount    wire.Decimal   `json:"amount"`
		Total     wire.Decimal   `json:"total"`
		Fee       wire.Decimal   `json:"fee"`
	} `json:"trades"`
}

func (w wireOrder) convert() (Order, error) {
	o := Order{
		ID:              w.ID,
		ClientOrderID:   w.ClientOrderID,
		Type:            wire.OrderType(w.Execution),
		TradeType:       strings.ToLower(w.TradeType),
		Status:          w.Status,
		Price:           string(w.Price),
		StopPrice:       string(w.Param1),
		Amount:          string(w.Amount),
		MatchedAmount:   string(w.MatchedAmount),
		UnmatchedAmount: string(w.UnmatchedAmount),
		AveragePrice:    string(w.AveragePrice),
		TotalPrice:      string(w.TotalPrice),
		TotalOrderPrice: string(w.TotalOrderPrice),
		Fee:             string(w.Fee),
		PairID:          w.PairID,
		StrategyID:      w.StrategyID,
		CreatedAt:       w.CreatedAt.Time,
	}
	if w.ID <= 0 {
		return Order{}, errors.New("the order has no id")
	}
	var marketErr, sideErr, partialErr error
	o.Partial, partialErr = wire.Flag("partial", w.Partial)
	o.Symbol, marketErr = wire.PairSymbol(w.Market)
	o.Side, sideErr = wire.Side(w.Type)
	err := errors.Join(marketErr, sideErr, partialErr, wire.Require("execution", o.Type, "status", o.Status, "amount", o.Amount,
		"matchedAmount", o.MatchedAmount, "unmatchedAmount", o.UnmatchedAmount))
	if o.Type == OrderTypeLimit || o.Type == OrderTypeStopLimit {
		err = errors.Join(err, wire.Require("price", o.Price))
	}
	if err != nil {
		return Order{}, fmt.Errorf("order %d: %w", w.ID, err)
	}
	for _, e := range w.ExitOrders {
		o.ExitOrders = append(o.ExitOrders, ExitOrderState{
			ExitOrder: ExitOrder{string(e.Price), string(e.StopPrice), string(e.StopLimitPrice), e.ClientOrderID},
			Status:    e.Status,
			OrderID:   e.OrderID,
			Reason:    e.Reason,
		})
	}
	for _, t := range w.Trades {
		if t.ID <= 0 {
			return Order{}, fmt.Errorf("order %d: a trade has no id", w.ID)
		}
		o.Trades = append(o.Trades, OrderTrade{t.ID, t.Timestamp.Time, string(t.Price), string(t.Amount), string(t.Total), string(t.Fee)})
	}
	return o, nil
}

func convertOrders(w []wireOrder) ([]Order, error) {
	orders := make([]Order, len(w))
	for i := range w {
		var err error
		if orders[i], err = w[i].convert(); err != nil {
			return nil, err
		}
	}
	return orders, nil
}

type wireOrderResult struct {
	Order wireOrder `json:"order"`
}

func (w wireOrderResult) convert() (*Order, error) {
	order, err := w.Order.convert()
	if err != nil {
		return nil, err
	}
	return &order, nil
}

// write is a private request that changes something and is never repeated.
func write(path string, body any) request {
	return request{method: http.MethodPost, path: path, body: body, private: true}
}

// PlaceOrder places an order and never repeats the request.
//
// If the error matches ErrOutcomeUnknown, the order may exist, and it may even be
// filled. Look for its ClientOrderID in the result of Orders, for this market and
// with all statuses. Do not use Order for that, because it finds a ClientOrderID
// only while the order is open. Use a new context if the old one has ended. If the
// error is a DecodeError with an OrderID, Order finds the order by that id.
//
// A late order can still appear after the list was read. Before you send the order
// again, check more than once, and use the same ClientOrderID. Even then it can be
// placed twice: Nobitex rejects a ClientOrderID only while an order with it is
// open, and an equal order only within 10 seconds.
//
// Any other error means that this request placed no order. It says nothing about
// an order that you sent before. After CodeDuplicateClientOrderID and
// CodeDuplicateOrder an earlier order probably exists, so look for it as above.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/spot_trade/%D8%AB%D8%A8%D8%AA-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4-%D8%AC%D8%AF%DB%8C%D8%AF-%D8%A7%D8%B3%D9%BE%D8%A7%D8%AA
func (c *Client) PlaceOrder(ctx context.Context, r OrderRequest) (*Order, error) {
	body, err := r.wire()
	if err != nil {
		return nil, invalid("PlaceOrder", "%w", err)
	}
	return fetch(ctx, c, "PlaceOrder", write("/market/orders/add", body), wireOrderResult.convert)
}

// PlaceOCO places a pair of orders and returns the limit order and the stop limit
// order. See PlaceOrder about errors.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/spot_trade/%D8%AB%D8%A8%D8%AA-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4-%D8%AC%D8%AF%DB%8C%D8%AF-%D8%A7%D8%B3%D9%BE%D8%A7%D8%AA
func (c *Client) PlaceOCO(ctx context.Context, r OCORequest) ([]Order, error) {
	body := wireNewOrder{
		Side: r.Side, SrcCurrency: r.SrcCurrency, DstCurrency: r.DstCurrency, Amount: r.Amount, Mode: "oco",
		Price: r.Price, StopPrice: r.StopPrice, StopLimitPrice: r.StopLimitPrice, ClientOrderID: r.ClientOrderID, Pro: r.AllowDuplicate,
	}
	err := errors.Join(body.check(), wire.Require("Price", r.Price, "StopPrice", r.StopPrice, "StopLimitPrice", r.StopLimitPrice))
	if err != nil {
		return nil, invalid("PlaceOCO", "%w", err)
	}
	return fetch(ctx, c, "PlaceOCO", write("/market/orders/add", body), func(w struct {
		Orders []wireOrder `json:"orders"`
	}) ([]Order, error) {
		if len(w.Orders) != 2 {
			return nil, fmt.Errorf("it has %d orders instead of 2", len(w.Orders))
		}
		return convertOrders(w.Orders)
	})
}

// ReplaceOrder cancels an open order and places a new one in the same market. See
// PlaceOrder about errors.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/spot_trade/%D8%AC%D8%A7%DB%8C%DA%AF%D8%B2%DB%8C%D9%86%DB%8C-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4-%D9%84%D8%BA%D9%88-%D9%88-%D8%AB%D8%A8%D8%AA
func (c *Client) ReplaceOrder(ctx context.Context, old OrderRef, r OrderRequest) (*ReplacedOrder, error) {
	order, err := r.wire()
	if err = errors.Join(old.check(), err); err != nil {
		return nil, invalid("ReplaceOrder", "%w", err)
	}
	body := struct {
		ID            int64  `json:"cancelOrderId,omitempty"`
		ClientOrderID string `json:"cancelClientOrderId,omitempty"`
		wireNewOrder
	}{old.ID, old.ClientOrderID, order}
	return fetch(ctx, c, "ReplaceOrder", write("/market/orders/replace", body), func(w struct {
		Canceled wireOrder `json:"canceledOrder"`
		Placed   wireOrder `json:"order"`
	}) (*ReplacedOrder, error) {
		orders, err := convertOrders([]wireOrder{w.Canceled, w.Placed})
		if err != nil {
			return nil, err
		}
		return &ReplacedOrder{orders[0], orders[1]}, nil
	})
}

// EditExitOrder replaces the exit order of an open limit order, or removes it if
// exit is nil. Nobitex offers this to some users only.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/spot_trade/%D9%88%DB%8C%D8%B1%D8%A7%DB%8C%D8%B4-%D8%AD%D8%AF-%D8%B3%D9%88%D8%AF-%D9%88-%D8%AD%D8%AF-%D8%B6%D8%B1%D8%B1-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4-%D8%A7%D8%B3%D9%BE%D8%A7%D8%AA
func (c *Client) EditExitOrder(ctx context.Context, orderID int64, exit *ExitOrder) (*Order, error) {
	body := struct {
		ID         int64       `json:"id"`
		ExitOrders []ExitOrder `json:"exitOrders"`
	}{orderID, []ExitOrder{}}
	if orderID <= 0 {
		return nil, invalid("EditExitOrder", "the order id is not positive")
	}
	if exit != nil {
		if err := exit.check(); err != nil {
			return nil, invalid("EditExitOrder", "%w", err)
		}
		body.ExitOrders = append(body.ExitOrders, *exit)
	}
	return fetch(ctx, c, "EditExitOrder", write("/market/orders/edit-exit-orders", body), wireOrderResult.convert)
}

// CancelOrder cancels an open order and returns it. If the order belongs to an
// OCO pair, both are canceled. An order that is already done is an APIError with
// its status in the message. After an ErrOutcomeUnknown, check the order with
// Order and its ID, or cancel it again.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/spot_trade/%D9%84%D8%BA%D9%88-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4
func (c *Client) CancelOrder(ctx context.Context, ref OrderRef) (*Order, error) {
	if err := ref.check(); err != nil {
		return nil, invalid("CancelOrder", "%w", err)
	}
	body := struct {
		ID            int64  `json:"order,omitempty"`
		ClientOrderID string `json:"clientOrderId,omitempty"`
		Status        string `json:"status"`
	}{ref.ID, ref.ClientOrderID, "canceled"}
	request := write("/market/orders/update-status", body)
	request.failsWithOrder = true
	return fetch(ctx, c, "CancelOrder", request, wireOrderResult.convert)
}

// CancelOrders cancels all active orders that match r. Nobitex does not say which
// ones. It leaves out stop orders that have not been triggered, except those of an
// OCO pair.
//
// Nobitex does not document what happens if this fails halfway. So an error matches
// ErrOutcomeUnknown whenever some orders may already be canceled, also if Nobitex
// answered with a failure. Read OpenOrders then to see what is left.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/spot_trade/%D9%84%D8%BA%D9%88-%D8%AC%D9%85%D8%B9%DB%8C-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4%D8%A7%D8%AA-%D9%82%D8%AF%DB%8C%D9%85%DB%8C
func (c *Client) CancelOrders(ctx context.Context, r CancelOrdersRequest) error {
	filters := r
	filters.All = false
	err := errors.Join(
		checkValue("Type", r.Type, validTypes),
		checkValue("TradeType", r.TradeType, []string{TradeTypeSpot, TradeTypeMargin}),
	)
	switch {
	case err != nil:
	case r.All != (filters == CancelOrdersRequest{}):
		err = errors.New("set either All or at least one other field")
	case r.OlderThan != 0 && r.OlderThan < time.Second:
		err = errors.New("OlderThan must be at least a second")
	}
	if err != nil {
		return invalid("CancelOrders", "%w", err)
	}

	body := struct {
		Hours       float64 `json:"hours,omitempty"`
		Type        string  `json:"execution,omitempty"`
		TradeType   string  `json:"tradeType,omitempty"`
		SrcCurrency string  `json:"srcCurrency,omitempty"`
		DstCurrency string  `json:"dstCurrency,omitempty"`
	}{r.OlderThan.Hours(), r.Type, r.TradeType, r.SrcCurrency, r.DstCurrency}
	request := write("/market/orders/cancel-old", body)
	request.bulk = true
	_, err = fetch(ctx, c, "CancelOrders", request, func(w struct {
		Status string `json:"status"`
	}) (struct{}, error) {
		return struct{}{}, wire.Require("status", w.Status)
	})
	return err
}

// Order returns one order. With a ClientOrderID it finds open orders only, see
// OrderRef.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/spot_trade/%D9%85%D8%B4%D8%A7%D9%87%D8%AF%D9%87-%D9%88%D8%B6%D8%B9%DB%8C%D8%AA-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4
func (c *Client) Order(ctx context.Context, ref OrderRef) (*Order, error) {
	if err := ref.check(); err != nil {
		return nil, invalid("Order", "%w", err)
	}
	body := struct {
		ID            int64  `json:"id,omitempty"`
		ClientOrderID string `json:"clientOrderId,omitempty"`
	}(ref)
	return fetch(ctx, c, "Order", read("/market/orders/status", body), wireOrderResult.convert)
}

// Orders returns the orders of the user.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/spot_trade/%D9%81%D9%87%D8%B1%D8%B3%D8%AA-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4-%D9%87%D8%A7%DB%8C-%DA%A9%D8%A7%D8%B1%D8%A8%D8%B1
func (c *Client) Orders(ctx context.Context, q OrdersQuery) (*OrderPage, error) {
	if q.Status == "" {
		q.Status = OrdersAll
	}
	return c.orders(ctx, "Orders", q)
}

// OpenOrders returns the orders that can still be filled. The Status of q must be
// empty.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/spot_trade/%D9%81%D9%87%D8%B1%D8%B3%D8%AA-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4-%D9%87%D8%A7%DB%8C-%DA%A9%D8%A7%D8%B1%D8%A8%D8%B1
func (c *Client) OpenOrders(ctx context.Context, q OrdersQuery) (*OrderPage, error) {
	if q.Status != "" && q.Status != OrdersOpen {
		return nil, invalid("OpenOrders", "Status is %.40q, use Orders", q.Status)
	}
	q.Status = OrdersOpen
	return c.orders(ctx, "OpenOrders", q)
}

func (c *Client) orders(ctx context.Context, op string, q OrdersQuery) (*OrderPage, error) {
	err := errors.Join(checkValue("Side", q.Side, validSides), checkValue("Type", q.Type, validTypes))
	switch {
	case err != nil:
	case q.Page < 0 || q.PageSize < 0 || q.FromID < 0:
		err = errors.New("Page, PageSize or FromID is negative")
	case q.Page != 0 && q.FromID != 0:
		err = errors.New("Page and FromID cannot be used together")
	}
	if err != nil {
		return nil, invalid(op, "%w", err)
	}

	// Without details=2, orders have no id and no status.
	query := url.Values{"status": {q.Status}, "details": {"2"}}
	setText(query, "srcCurrency", q.SrcCurrency)
	setText(query, "dstCurrency", q.DstCurrency)
	setText(query, "type", q.Side)
	setText(query, "execution", q.Type)
	setText(query, "tradeType", q.TradeType)
	setText(query, "order", q.SortBy)
	setInt(query, "strategyId", q.StrategyID)
	setInt(query, "fromId", q.FromID)
	setInt(query, "page", int64(q.Page))
	setInt(query, "pageSize", int64(q.PageSize))
	if q.WithTrades {
		query.Set("includeTrades", "true")
	}
	r := get("/market/orders/list", query)
	r.private = true
	return fetch(ctx, c, op, r, func(w struct {
		Orders  []wireOrder `json:"orders"`
		HasNext *bool       `json:"hasNext"`
	}) (*OrderPage, error) {
		if w.Orders == nil {
			return nil, errors.New("orders is missing")
		}
		orders, err := convertOrders(w.Orders)
		if err != nil {
			return nil, err
		}
		hasNext, err := wire.Flag("hasNext", w.HasNext)
		if err != nil {
			return nil, err
		}
		return &OrderPage{orders, hasNext}, nil
	})
}

// MyTrades returns the trades of the user in the last 180 days, newest first.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/spot_trade/%D9%81%D9%87%D8%B1%D8%B3%D8%AA-%D9%85%D8%B9%D8%A7%D9%85%D9%84%D8%A7%D8%AA-%DA%A9%D8%A7%D8%B1%D8%A8%D8%B1
func (c *Client) MyTrades(ctx context.Context, q TradesQuery) (*TradePage, error) {
	err := checkValue("Side", q.Side, validSides)
	switch {
	case err != nil:
	case (q.SrcCurrency == "") != (q.DstCurrency == ""):
		err = errors.New("set both SrcCurrency and DstCurrency, or none")
	case q.Page < 0 || q.PageSize < 0 || q.FromID < 0:
		err = errors.New("Page, PageSize or FromID is negative")
	}
	if err != nil {
		return nil, invalid("MyTrades", "%w", err)
	}

	query := url.Values{}
	setText(query, "srcCurrency", q.SrcCurrency)
	setText(query, "dstCurrency", q.DstCurrency)
	setText(query, "tradeType", q.Side)
	setInt(query, "fromId", q.FromID)
	setInt(query, "page", int64(q.Page))
	setInt(query, "pageSize", int64(q.PageSize))
	if q.OldestFirst {
		query.Set("tradeOrder", "asc")
	}
	r := get("/market/trades/list", query)
	r.private = true
	return fetch(ctx, c, "MyTrades", r, wireMyTrades.convert)
}

type wireMyTrades struct {
	Trades []struct {
		ID        int64          `json:"id"`
		OrderID   int64          `json:"orderId"`
		Market    string         `json:"market"`
		Type      string         `json:"type"`
		Price     wire.Decimal   `json:"price"`
		Amount    wire.Decimal   `json:"amount"`
		Total     wire.Decimal   `json:"total"`
		Fee       wire.Decimal   `json:"fee"`
		Timestamp wire.Timestamp `json:"timestamp"`
	} `json:"trades"`
	HasNext *bool `json:"hasNext"`
}

func (w wireMyTrades) convert() (*TradePage, error) {
	if w.Trades == nil {
		return nil, errors.New("trades is missing")
	}
	trades := make([]MyTrade, len(w.Trades))
	for i, t := range w.Trades {
		if t.ID <= 0 {
			return nil, errors.New("a trade has no id")
		}
		symbol, marketErr := wire.PairSymbol(t.Market)
		side, sideErr := wire.Side(t.Type)
		err := errors.Join(marketErr, sideErr, wire.Require("price", string(t.Price), "amount", string(t.Amount)))
		if err != nil {
			return nil, fmt.Errorf("trade %d: %w", t.ID, err)
		}
		trades[i] = MyTrade{t.ID, t.OrderID, symbol, side, string(t.Price), string(t.Amount), string(t.Total), string(t.Fee), t.Timestamp.Time}
	}
	hasNext, err := wire.Flag("hasNext", w.HasNext)
	if err != nil {
		return nil, err
	}
	return &TradePage{trades, hasNext}, nil
}
