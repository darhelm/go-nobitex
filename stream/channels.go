package stream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/centrifugal/centrifuge-go"

	nobitex "github.com/darhelm/go-nobitex"
	"github.com/darhelm/go-nobitex/internal/wire"
)

// OrderFailed is the Status of an OrderUpdate for an order that was rejected.
const OrderFailed = "Failed"

// OrderUpdate is a change of an order of the user.
type OrderUpdate struct {
	OrderID       int64
	ClientOrderID string // empty if none was set
	Symbol        string // such as "BTCIRT"
	Side          string // nobitex.SideBuy or nobitex.SideSell
	Type          string // nobitex.OrderTypeLimit, ...
	TradeType     string // nobitex.TradeTypeSpot, ...
	Status        string // nobitex.OrderStatusActive, ..., or OrderFailed
	Price         string // empty for market orders
	StopPrice     string // empty unless it is a stop order
	Amount        string
	FilledAmount  string
	AveragePrice  string    // of the filled amount, can be empty
	Fee           string    // for a buy in the source currency, for a sell in the quote currency
	Time          time.Time // zero if Nobitex sent no readable time
	LastFillTime  time.Time // zero before the first trade

	// The trade that caused the update, if one did.
	TradeID     int64
	TradePrice  string
	TradeAmount string

	// Code and Message tell why an order failed. Such an update has no other
	// fields than these, Status and ClientOrderID.
	Code    string
	Message string
}

// MyTrade is a trade of the user.
type MyTrade struct {
	nobitex.MyTrade
	IsMaker bool
}

// Subscription is a subscription to one channel.
type Subscription struct {
	client  *Client
	channel string
	sub     *centrifuge.Subscription
	ended   bool // by Unsubscribe, guarded by the mutex of the queue
}

// Channel returns the name of the channel.
func (s *Subscription) Channel() string { return s.channel }

// Unsubscribe ends the subscription. No handler of it starts afterwards. It can
// be called more than once.
func (s *Subscription) Unsubscribe() {
	s.client.queue.end(s)
	_ = s.sub.Unsubscribe() // fails only if the client is closed
	_ = s.client.conn.RemoveSubscription(s.sub)
}

// subscribe opens a channel whose messages are read as W and handled as T.
func subscribe[W, T any](c *Client, channel string, handler func(T), convert func(W) (T, error)) (*Subscription, error) {
	if handler == nil {
		return nil, errors.New("nobitex: the handler is nil")
	}
	if c.closed.Load() {
		return nil, ErrClosed
	}
	sub, err := c.conn.NewSubscription(channel)
	if err != nil {
		return nil, fmt.Errorf("nobitex: channel %s: %w", channel, err)
	}
	s := &Subscription{client: c, channel: channel, sub: sub}
	report := func(e *ChannelError) {
		e.Channel = channel
		// Unreadable messages wait like the others.
		c.report(call{sub: s, message: e.Data != nil}, e)
	}

	sub.OnPublication(func(e centrifuge.PublicationEvent) {
		value, err := decode(e.Data, convert)
		if err != nil {
			report(&ChannelError{Data: e.Data, Err: fmt.Errorf("the message cannot be read: %w", err)})
			return
		}
		c.queue.push(call{sub: s, message: true, run: func() { handler(value) }})
	})
	again := false
	sub.OnSubscribed(func(e centrifuge.SubscribedEvent) {
		if again && !e.Recovered {
			report(&ChannelError{Err: ErrMessagesLost})
		}
		again = true
		if c.opts.OnSubscribe != nil {
			c.queue.push(call{sub: s, run: func() { c.opts.OnSubscribe(channel) }})
		}
	})
	sub.OnError(func(e centrifuge.SubscriptionErrorEvent) {
		if isFinal(e.Error) {
			return // OnUnsubscribed follows
		}
		channelErr := &ChannelError{Err: errors.Unwrap(e.Error)}
		var refusal *centrifuge.Error
		if errors.As(e.Error, &refusal) {
			channelErr.Code = refusal.Code
		}
		report(channelErr)
	})
	sub.OnUnsubscribed(func(e centrifuge.UnsubscribedEvent) {
		_ = c.conn.RemoveSubscription(sub)
		if e.Reason == "" {
			e.Reason = "the server ended the subscription without a reason"
		}
		report(&ChannelError{Code: e.Code, Final: true, Err: errors.New(e.Reason)})
	})
	if sub.Subscribe() != nil {
		return nil, ErrClosed
	}
	return s, nil
}

func decode[W, T any](data []byte, convert func(W) (T, error)) (T, error) {
	var (
		message W
		zero    T
	)
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return zero, errors.New("it is null")
	}
	if err := json.Unmarshal(data, &message); err != nil {
		return zero, err
	}
	return convert(message)
}

var validSymbol = regexp.MustCompile(`^[A-Z0-9_]+$`)

// market builds the name of a public channel. The server accepts a wrong symbol
// and then never sends anything, so the form is checked here.
func market(prefix, symbol, suffix string) (string, error) {
	if !validSymbol.MatchString(symbol) {
		return "", fmt.Errorf("nobitex: %.40q is not a symbol such as \"BTCIRT\"", symbol)
	}
	return "public:" + prefix + symbol + suffix, nil
}

// SubscribeOrderBook calls handler with the best 24 levels of a market, such as
// "BTCIRT", after every change. Each update is complete and replaces the last.
//
// See https://apidocs.nobitex.ir/websocket/websocket-orderbook-channel.
func (c *Client) SubscribeOrderBook(symbol string, handler func(nobitex.OrderBook)) (*Subscription, error) {
	channel, err := market("orderbook-", symbol, "")
	if err != nil {
		return nil, err
	}
	return subscribe(c, channel, handler, newOrderBook)
}

// SubscribeOrderBookDepth is SubscribeOrderBook with 5 or 24 levels, checked for
// changes every 100 milliseconds or every second. Nobitex has it for selected
// markets only. For others, nothing arrives.
//
// See https://apidocs.nobitex.ir/websocket/websocket-orderbook-depth-channel.
func (c *Client) SubscribeOrderBookDepth(symbol string, levels int, interval time.Duration, handler func(nobitex.OrderBook)) (*Subscription, error) {
	if levels != 5 && levels != 24 {
		return nil, errors.New("nobitex: levels must be 5 or 24")
	}
	if interval != 100*time.Millisecond && interval != time.Second {
		return nil, errors.New("nobitex: interval must be 100ms or 1s")
	}
	channel, err := market("orderbook-", symbol, fmt.Sprintf("-%d-%dms", levels, interval.Milliseconds()))
	if err != nil {
		return nil, err
	}
	return subscribe(c, channel, handler, newOrderBook)
}

func newOrderBook(w wire.Book[nobitex.Level]) (nobitex.OrderBook, error) {
	return nobitex.OrderBook{Bids: w.Bids, Asks: w.Asks, LastTradePrice: string(w.LastTradePrice), UpdatedAt: w.LastUpdate.Time}, w.Check()
}

// SubscribeTrades calls handler for every trade in a market.
//
// See https://apidocs.nobitex.ir/websocket/websocket-public-trades-channel.
func (c *Client) SubscribeTrades(symbol string, handler func(nobitex.Trade)) (*Subscription, error) {
	channel, err := market("trades-", symbol, "")
	if err != nil {
		return nil, err
	}
	return subscribe(c, channel, handler, func(w struct {
		Price  wire.Decimal `json:"price"`
		Volume wire.Decimal `json:"volume"`
		Type   string       `json:"type"`
		Time   wire.Millis  `json:"time"`
	}) (nobitex.Trade, error) {
		side, err := wire.Side(w.Type)
		return nobitex.Trade{Time: w.Time.Time, Price: string(w.Price), Amount: string(w.Volume), Side: side},
			errors.Join(err, wire.Require("price", string(w.Price), "volume", string(w.Volume)), requireTime(w.Time.Time))
	})
}

func requireTime(t time.Time) error {
	if t.IsZero() {
		return errors.New("the time is missing")
	}
	return nil
}

var resolutions = []string{"1", "5", "15", "30", "60", "180", "240", "360", "720", "D", "1D", "2D", "3D"}

// SubscribeCandles calls handler with the current candle of a market about every
// 10 seconds. The resolution is a number of minutes (1, 5, 15, 30, 60, 180, 240,
// 360 or 720) or days (D, 2D or 3D).
//
// See https://apidocs.nobitex.ir/websocket/websocket-candle-channel.
func (c *Client) SubscribeCandles(symbol, resolution string, handler func(nobitex.Candle)) (*Subscription, error) {
	if !slices.Contains(resolutions, resolution) {
		return nil, fmt.Errorf("nobitex: resolution is %.40q, want one of %q", resolution, resolutions)
	}
	channel, err := market("candle-", symbol, "-"+resolution)
	if err != nil {
		return nil, err
	}
	return subscribe(c, channel, handler, func(w struct {
		Time   wire.Seconds `json:"t"`
		Open   wire.Decimal `json:"o"`
		High   wire.Decimal `json:"h"`
		Low    wire.Decimal `json:"l"`
		Close  wire.Decimal `json:"c"`
		Volume wire.Decimal `json:"v"`
	}) (nobitex.Candle, error) {
		candle := nobitex.Candle{
			Time: w.Time.Time, Open: string(w.Open), High: string(w.High), Low: string(w.Low), Close: string(w.Close), Volume: string(w.Volume),
		}
		return candle, errors.Join(requireTime(w.Time.Time),
			wire.Require("o", candle.Open, "h", candle.High, "l", candle.Low, "c", candle.Close, "v", candle.Volume))
	})
}

// SubscribeTicker calls handler with the statistics of a market when they change.
//
// See https://apidocs.nobitex.ir/websocket/websocket-market-stats-channel.
func (c *Client) SubscribeTicker(symbol string, handler func(nobitex.Ticker)) (*Subscription, error) {
	channel, err := market("market-stats-", symbol, "")
	if err != nil {
		return nil, err
	}
	return subscribe(c, channel, handler, newTicker)
}

// SubscribeTickers calls handler with the statistics of all markets by symbol,
// such as "BTCIRT". Each message is large.
//
// See https://apidocs.nobitex.ir/websocket/websocket-market-stats-channel.
func (c *Client) SubscribeTickers(handler func(map[string]nobitex.Ticker)) (*Subscription, error) {
	return subscribe(c, "public:market-stats-all", handler, func(w map[string]wire.Ticker) (map[string]nobitex.Ticker, error) {
		if len(w) == 0 {
			return nil, errors.New("there are no markets")
		}
		tickers := make(map[string]nobitex.Ticker, len(w))
		for pair, t := range w {
			symbol, err := wire.PairSymbol(pair)
			if err != nil {
				return nil, err
			}
			if tickers[symbol], err = newTicker(t); err != nil {
				return nil, fmt.Errorf("%s: %w", symbol, err)
			}
		}
		return tickers, nil
	})
}

func newTicker(w wire.Ticker) (nobitex.Ticker, error) {
	isClosed, err := wire.Flag("isClosed", w.IsClosed)
	return nobitex.Ticker{
		IsClosed:     isClosed,
		ClosedReason: w.ClosedReason,
		BestSell:     string(w.BestSell),
		BestBuy:      string(w.BestBuy),
		VolumeSrc:    string(w.VolumeSrc),
		VolumeDst:    string(w.VolumeDst),
		Latest:       string(w.Latest),
		Mark:         string(w.Mark),
		DayLow:       string(w.DayLow),
		DayHigh:      string(w.DayHigh),
		DayOpen:      string(w.DayOpen),
		DayClose:     string(w.DayClose),
		DayChange:    string(w.DayChange),
	}, err
}

// private builds the name of a private channel. This needs a REST request.
func (c *Client) private(ctx context.Context, name string) (string, error) {
	if c.opts.API == nil {
		return "", fmt.Errorf("nobitex: channel private:%s: %w: set API in Options", name, nobitex.ErrNoCredentials)
	}
	param, err := c.opts.API.WebSocketAuthParam(ctx)
	if err != nil {
		return "", err
	}
	return "private:" + name + "#" + param, nil
}

// SubscribeMyOrders calls handler for every change of an order of the user. It
// needs Options.API, and ctx is for the REST request that finds the channel.
//
// See https://apidocs.nobitex.ir/websocket/websocket-private-orders-channel.
func (c *Client) SubscribeMyOrders(ctx context.Context, handler func(OrderUpdate)) (*Subscription, error) {
	channel, err := c.private(ctx, "orders")
	if err != nil {
		return nil, err
	}
	return subscribe(c, channel, handler, wireOrderUpdate.convert)
}

type wireOrderUpdate struct {
	OrderID        int64            `json:"orderId"`
	ClientOrderID  string           `json:"clientOrderId"`
	SrcCurrency    string           `json:"srcCurrency"`
	DstCurrency    string           `json:"dstCurrency"`
	Side           string           `json:"side"`
	OrderType      string           `json:"orderType"`
	MarketType     string           `json:"marketType"`
	Status         string           `json:"status"`
	Price          wire.OrderPrice  `json:"price"`
	Param1         wire.Decimal     `json:"param1"`
	Amount         wire.Decimal     `json:"amount"`
	FilledAmount   wire.Decimal     `json:"filledAmount"`
	AvgFilledPrice wire.Decimal     `json:"avgFilledPrice"`
	Fee            wire.Decimal     `json:"fee"`
	EventTime      wire.LooseMillis `json:"eventTime"`
	LastFillTime   wire.LooseMillis `json:"lastFillTime"`
	TradeID        int64            `json:"tradeId"`
	TradePrice     wire.Decimal     `json:"tradePrice"`
	TradeAmount    wire.Decimal     `json:"tradeAmount"`
	Code           string           `json:"code"`
	Message        string           `json:"message"`
}

func (w wireOrderUpdate) convert() (OrderUpdate, error) {
	if w.Status == OrderFailed {
		return OrderUpdate{Status: w.Status, Code: w.Code, Message: w.Message, ClientOrderID: w.ClientOrderID}, nil
	}
	side, sideErr := wire.Side(w.Side)
	var idErr error
	if w.OrderID <= 0 {
		idErr = errors.New("orderId is missing")
	}
	err := errors.Join(idErr, sideErr, wire.Require("status", w.Status, "srcCurrency", w.SrcCurrency, "dstCurrency", w.DstCurrency,
		"orderType", w.OrderType, "amount", string(w.Amount)))
	return OrderUpdate{
		OrderID:       w.OrderID,
		ClientOrderID: w.ClientOrderID,
		Symbol:        wire.Symbol(w.SrcCurrency, w.DstCurrency),
		Side:          side,
		Type:          wire.OrderType(w.OrderType),
		TradeType:     strings.ToLower(w.MarketType),
		Status:        w.Status,
		Price:         string(w.Price),
		StopPrice:     string(w.Param1),
		Amount:        string(w.Amount),
		FilledAmount:  string(w.FilledAmount),
		AveragePrice:  string(w.AvgFilledPrice),
		Fee:           string(w.Fee),
		Time:          w.EventTime.Time,
		LastFillTime:  w.LastFillTime.Time,
		TradeID:       w.TradeID,
		TradePrice:    string(w.TradePrice),
		TradeAmount:   string(w.TradeAmount),
	}, err
}

// SubscribeMyTrades calls handler for every trade of the user. It needs
// Options.API, and ctx is for the REST request that finds the channel.
//
// See https://apidocs.nobitex.ir/websocket/websocket-private-trades-channel.
func (c *Client) SubscribeMyTrades(ctx context.Context, handler func(MyTrade)) (*Subscription, error) {
	channel, err := c.private(ctx, "trades")
	if err != nil {
		return nil, err
	}
	return subscribe(c, channel, handler, func(w struct {
		ID          int64            `json:"id"`
		OrderID     int64            `json:"orderId"`
		SrcCurrency string           `json:"srcCurrency"`
		DstCurrency string           `json:"dstCurrency"`
		Type        string           `json:"type"`
		Price       wire.Decimal     `json:"price"`
		Amount      wire.Decimal     `json:"amount"`
		Total       wire.Decimal     `json:"total"`
		Fee         wire.Decimal     `json:"fee"`
		Time        wire.LooseMillis `json:"time"`
		IsMaker     *bool            `json:"isMaker"`
	}) (MyTrade, error) {
		side, err := wire.Side(w.Type)
		trade := nobitex.MyTrade{
			ID: w.ID, OrderID: w.OrderID, Symbol: wire.Symbol(w.SrcCurrency, w.DstCurrency), Side: side,
			Price: string(w.Price), Amount: string(w.Amount), Total: string(w.Total), Fee: string(w.Fee), Time: w.Time.Time,
		}
		isMaker, flagErr := wire.Flag("isMaker", w.IsMaker)
		if w.ID <= 0 {
			err = errors.Join(err, errors.New("the trade has no id"))
		}
		return MyTrade{trade, isMaker}, errors.Join(err, flagErr,
			wire.Require("srcCurrency", w.SrcCurrency, "dstCurrency", w.DstCurrency, "price", trade.Price, "amount", trade.Amount))
	})
}
