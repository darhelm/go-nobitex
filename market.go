package nobitex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darhelm/go-nobitex/internal/wire"
)

// Level is one price level of an order book.
type Level struct {
	Price  string
	Amount string
}

// OrderBook is the open orders of one market. Both sides start with the best
// price.
type OrderBook struct {
	Bids []Level
	Asks []Level

	// LastTradePrice is empty for a market without trades.
	LastTradePrice string
	UpdatedAt      time.Time
}

// Trade is a public trade.
type Trade struct {
	Time   time.Time
	Price  string
	Amount string
	Side   string // SideBuy or SideSell
}

// Ticker is the state of a market and its last 24 hours. Fields that Nobitex did
// not send are empty. In a closed market prices can also be "0".
type Ticker struct {
	IsClosed     bool
	ClosedReason string // such as "NoData"

	BestSell  string
	BestBuy   string
	VolumeSrc string // in the traded currency
	VolumeDst string // in the quote currency
	Latest    string // price of the last trade
	Mark      string // price on world markets, empty for some markets
	DayLow    string
	DayHigh   string
	DayOpen   string
	DayClose  string
	DayChange string // in percent
}

// Candle is the price range and volume of one period.
type Candle struct {
	Time   time.Time // start of the period
	Open   string
	High   string
	Low    string
	Close  string
	Volume string
}

// Market is a traded pair and its order limits.
type Market struct {
	Symbol      string // such as "BTCIRT"
	SrcCurrency string // such as "btc"
	DstCurrency string // such as "rls"

	// Amounts and prices of orders are multiples of these steps.
	AmountStep string
	PriceStep  string

	// The value of an order, in DstCurrency. Empty means no published limit.
	MinOrderValue string
	MaxOrderValue string
}

// Config is the public configuration of the exchange.
type Config struct {
	Currencies        []string
	ActiveCurrencies  []string
	TestingCurrencies []string
	Coins             []Coin
	Markets           []Market
	FeeLevels         []FeeLevel // ordered by MinVolume
}

// Coin is a currency and its networks.
type Coin struct {
	Currency string // such as "btc"
	Name     string

	// Scale is how many coins one traded unit holds, such as "1000" for 1k_shib.
	Scale            string
	DisplayPrecision string
	DefaultNetwork   string
	Networks         []Network // ordered by Network
}

// Network is a blockchain that a coin can be moved on.
type Network struct {
	Network          string // such as "BSC"
	Name             string
	IsDefault        bool
	DepositEnabled   bool
	WithdrawEnabled  bool
	MinConfirmations int
	DepositMin       string
	WithdrawMin      string
	WithdrawMax      string
	WithdrawFee      string
	WithdrawStep     string
	AddressRegex     string
	MemoRegex        string // empty without a memo
	ContractAddress  string // empty for native coins
	Decimals         int
}

// FeeLevel is the trading fees, in percent, from a trade volume up. Rial and
// Tether are the quote currencies.
type FeeLevel struct {
	MinVolume   string
	MakerRial   string
	TakerRial   string
	MakerTether string
	TakerTether string
}

// TickersQuery selects markets by currency codes, such as "btc" and "rls". An
// empty list selects all.
type TickersQuery struct {
	SrcCurrencies []string
	DstCurrencies []string
}

// CandlesQuery limits a list of candles. Nobitex returns at most 500.
type CandlesQuery struct {
	From time.Time

	// To is the current time if it is zero.
	To time.Time

	// Limit is the number of candles before To. It is used instead of From.
	Limit int

	// Page starts at 1.
	Page int
}

// Symbol returns the market symbol of two currency codes. Rial markets end in
// IRT: Symbol("btc", "rls") is "BTCIRT".
func Symbol(srcCurrency, dstCurrency string) string { return wire.Symbol(srcCurrency, dstCurrency) }

func get(path string, query url.Values) request {
	return request{method: http.MethodGet, path: path, query: query, retry: true}
}

func invalid(op, format string, args ...any) error {
	return fmt.Errorf("nobitex: %s: %w", op, fmt.Errorf(format, args...))
}

// getMarket sends a GET whose last path element is a symbol.
func getMarket[W, T any](ctx context.Context, c *Client, op, path, symbol string, convert func(W) (T, error)) (T, error) {
	if symbol == "" {
		var zero T
		return zero, invalid(op, "the symbol is empty")
	}
	return fetch(ctx, c, op, get(path+url.PathEscape(symbol), nil), convert)
}

func newOrderBook(w wire.Book[Level]) (*OrderBook, error) {
	if err := w.Check(); err != nil {
		return nil, err
	}
	return &OrderBook{w.Bids, w.Asks, string(w.LastTradePrice), w.LastUpdate.Time}, nil
}

// OrderBook returns the best levels of a market, such as "BTCIRT".
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/market_data/%D8%AF%D8%B1%DB%8C%D8%A7%D9%81%D8%AA-%D8%AF%D9%81%D8%AA%D8%B1-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4%D8%A7%D8%AA-%D9%86%D8%B3%D8%AE%D9%87-%DB%B3
func (c *Client) OrderBook(ctx context.Context, symbol string) (*OrderBook, error) {
	if strings.EqualFold(symbol, "all") {
		return nil, invalid("OrderBook", "use OrderBooks for all markets")
	}
	return getMarket(ctx, c, "OrderBook", "/v3/orderbook/", symbol, newOrderBook)
}

// OrderBooks returns the order books of all markets, by symbol.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/market_data/%D8%AF%D8%B1%DB%8C%D8%A7%D9%81%D8%AA-%D8%AF%D9%81%D8%AA%D8%B1-%D8%B3%D9%81%D8%A7%D8%B1%D8%B4%D8%A7%D8%AA-%D9%86%D8%B3%D8%AE%D9%87-%DB%B3
func (c *Client) OrderBooks(ctx context.Context) (map[string]OrderBook, error) {
	return fetch(ctx, c, "OrderBooks", get("/v3/orderbook/all", nil), func(w map[string]json.RawMessage) (map[string]OrderBook, error) {
		delete(w, "status")
		if len(w) == 0 {
			return nil, errors.New("there are no order books")
		}
		books := make(map[string]OrderBook, len(w))
		for symbol, raw := range w {
			var side wire.Book[Level]
			err := json.Unmarshal(raw, &side)
			if err == nil {
				err = side.Check()
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", symbol, err)
			}
			book, _ := newOrderBook(side)
			books[symbol] = *book
		}
		return books, nil
	})
}

// Depth returns an order book with a wider price range than OrderBook. The
// amount of each level is the total of all levels up to that price.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/market_data/%D8%AF%D8%B1%DB%8C%D8%A7%D9%81%D8%AA-%D8%B9%D9%85%D9%82-%D8%A8%D8%A7%D8%B2%D8%A7%D8%B1
func (c *Client) Depth(ctx context.Context, symbol string) (*OrderBook, error) {
	return getMarket(ctx, c, "Depth", "/v2/depth/", symbol, func(w wire.Book[Level]) (*OrderBook, error) {
		// This endpoint sends the lowest bid first.
		if n := len(w.Bids); n > 1 {
			first, _ := strconv.ParseFloat(w.Bids[0].Price, 64)
			last, _ := strconv.ParseFloat(w.Bids[n-1].Price, 64)
			if first < last {
				slices.Reverse(w.Bids)
			}
		}
		return newOrderBook(w)
	})
}

// Trades returns the last trades of a market, newest first.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/market_data/%D8%AF%D8%B1%DB%8C%D8%A7%D9%81%D8%AA-%D9%85%D8%B9%D8%A7%D9%85%D9%84%D8%A7%D8%AA-%D8%A7%D8%AE%DB%8C%D8%B1
func (c *Client) Trades(ctx context.Context, symbol string) ([]Trade, error) {
	return getMarket(ctx, c, "Trades", "/v2/trades/", symbol, func(w wireTrades) ([]Trade, error) {
		if w.Trades == nil {
			return nil, errors.New("trades is missing")
		}
		trades := make([]Trade, len(w.Trades))
		for i, t := range w.Trades {
			side, err := wire.Side(t.Type)
			if err != nil {
				return nil, err
			}
			if err := wire.Require("price", string(t.Price), "volume", string(t.Volume)); err != nil {
				return nil, err
			}
			if t.Time.IsZero() {
				return nil, errors.New("time is missing")
			}
			trades[i] = Trade{t.Time.Time, string(t.Price), string(t.Volume), side}
		}
		return trades, nil
	})
}

type wireTrades struct {
	Trades []struct {
		Time   wire.Millis  `json:"time"`
		Price  wire.Decimal `json:"price"`
		Volume wire.Decimal `json:"volume"`
		Type   string       `json:"type"`
	} `json:"trades"`
}

// Tickers returns prices and statistics by symbol, such as "BTCIRT".
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/market_data/%D8%A2%D9%85%D8%A7%D8%B1-%D8%A8%D8%A7%D8%B2%D8%A7%D8%B1
func (c *Client) Tickers(ctx context.Context, q TickersQuery) (map[string]Ticker, error) {
	query := url.Values{}
	setText(query, "srcCurrency", strings.Join(q.SrcCurrencies, ","))
	setText(query, "dstCurrency", strings.Join(q.DstCurrencies, ","))
	return fetch(ctx, c, "Tickers", get("/market/stats", query), func(w wireStats) (map[string]Ticker, error) {
		if w.Stats == nil {
			return nil, errors.New("stats is missing")
		}
		tickers := make(map[string]Ticker, len(w.Stats))
		for pair, t := range w.Stats {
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

type wireStats struct {
	Stats map[string]wire.Ticker `json:"stats"`
}

func newTicker(w wire.Ticker) (Ticker, error) {
	isClosed, err := wire.Flag("isClosed", w.IsClosed)
	return Ticker{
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

// Candles returns the price history of a market, oldest first. The resolution is
// a number of minutes (1, 5, 15, 30, 60, 180, 240, 360 or 720) or days (D, 2D or
// 3D). Resolutions up to 30 minutes only go back a few days.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/market_data/%D8%AF%D8%B1%DB%8C%D8%A7%D9%81%D8%AA-%D8%AF%D8%A7%D8%AF%D9%87-%D9%87%D8%A7%DB%8C-ohlc
func (c *Client) Candles(ctx context.Context, symbol, resolution string, q CandlesQuery) ([]Candle, error) {
	if symbol == "" || resolution == "" {
		return nil, invalid("Candles", "the symbol or the resolution is empty")
	}
	if q.Limit < 0 || q.Page < 0 {
		return nil, invalid("Candles", "Limit or Page is negative")
	}
	if q.To.IsZero() {
		q.To = time.Now()
	}
	query := url.Values{"symbol": {symbol}, "resolution": {resolution}, "to": {strconv.FormatInt(q.To.Unix(), 10)}}
	if !q.From.IsZero() {
		query.Set("from", strconv.FormatInt(q.From.Unix(), 10))
	}
	setInt(query, "countback", int64(q.Limit))
	setInt(query, "page", int64(q.Page))
	return fetch(ctx, c, "Candles", get("/market/udf/history", query), wireCandles.convert)
}

type wireCandles struct {
	Status string         `json:"s"`
	Error  string         `json:"errmsg"`
	Time   []wire.Seconds `json:"t"`
	Open   []wire.Decimal `json:"o"`
	High   []wire.Decimal `json:"h"`
	Low    []wire.Decimal `json:"l"`
	Close  []wire.Decimal `json:"c"`
	Volume []wire.Decimal `json:"v"`
}

func (w wireCandles) convert() ([]Candle, error) {
	switch w.Status {
	case "ok":
	case "no_data":
		return []Candle{}, nil
	case "error":
		return nil, &APIError{Message: cmp.Or(w.Error, "unknown error")}
	default:
		return nil, fmt.Errorf("unknown status %.40q", w.Status)
	}
	n := len(w.Time)
	if w.Time == nil || len(w.Open) != n || len(w.High) != n || len(w.Low) != n || len(w.Close) != n || len(w.Volume) != n {
		return nil, errors.New("the candle columns are missing or have different lengths")
	}
	candles := make([]Candle, n)
	for i := range candles {
		candles[i] = Candle{
			w.Time[i].Time, string(w.Open[i]), string(w.High[i]), string(w.Low[i]), string(w.Close[i]), string(w.Volume[i]),
		}
		if err := wire.Require("o", candles[i].Open, "h", candles[i].High, "l", candles[i].Low, "c", candles[i].Close, "v", candles[i].Volume); err != nil {
			return nil, err
		}
		if candles[i].Time.IsZero() {
			return nil, errors.New("t is missing")
		}
	}
	return candles, nil
}

// Markets returns the traded pairs with their price and amount steps, ordered by
// symbol. Tickers tells which of them are closed.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/options/get-system-options
func (c *Client) Markets(ctx context.Context) ([]Market, error) {
	return fetch(ctx, c, "Markets", get("/v2/options", nil), func(w struct {
		Nobitex wireMarkets `json:"nobitex"`
	}) ([]Market, error) {
		return w.Nobitex.convert()
	})
}

type wireMarkets struct {
	AmountSteps map[string]wire.Decimal `json:"amountPrecisions"`
	PriceSteps  map[string]wire.Decimal `json:"pricePrecisions"`

	// By currency code. minOrders also has the same values by numeric id.
	MinOrders map[string]wire.Decimal `json:"minOrders"`
	MaxOrders map[string]wire.Decimal `json:"maxOrders"`
}

func (w wireMarkets) convert() ([]Market, error) {
	if len(w.AmountSteps) == 0 || len(w.AmountSteps) != len(w.PriceSteps) {
		return nil, errors.New("amountPrecisions and pricePrecisions are missing or do not match")
	}
	markets := make([]Market, 0, len(w.AmountSteps))
	for symbol, step := range w.AmountSteps {
		m := Market{Symbol: symbol, AmountStep: string(step), PriceStep: string(w.PriceSteps[symbol])}
		if err := wire.Require("amount step", m.AmountStep, "price step", m.PriceStep); err != nil {
			return nil, fmt.Errorf("%s: %w", symbol, err)
		}
		for dst, minimum := range w.MinOrders {
			if src, ok := strings.CutSuffix(symbol, Symbol("", dst)); ok && src != "" {
				m.SrcCurrency, m.DstCurrency = strings.ToLower(src), dst
				m.MinOrderValue, m.MaxOrderValue = string(minimum), string(w.MaxOrders[dst])
			}
		}
		if m.DstCurrency == "" {
			return nil, fmt.Errorf("%s: unknown quote currency", symbol)
		}
		markets = append(markets, m)
	}
	slices.SortFunc(markets, func(a, b Market) int { return cmp.Compare(a.Symbol, b.Symbol) })
	return markets, nil
}

// Config returns the currencies, coins, markets and trading fees. The response
// is large, so call it rarely.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/options/get-system-options
func (c *Client) Config(ctx context.Context) (*Config, error) {
	return fetch(ctx, c, "Config", get("/v2/options", nil), wireConfig.convert)
}

type wireConfig struct {
	Coins []struct {
		Coin             string                 `json:"coin"`
		Name             string                 `json:"name"`
		Scale            wire.Decimal           `json:"scale"`
		DisplayPrecision wire.Decimal           `json:"displayPrecision"`
		DefaultNetwork   string                 `json:"defaultNetwork"`
		Networks         map[string]wireNetwork `json:"networkList"`
	} `json:"coins"`
	Nobitex struct {
		All     []string `json:"allCurrencies"`
		Active  []string `json:"activeCurrencies"`
		Testing []string `json:"testingCurrencies"`
		wireMarkets
		Fees struct {
			Volumes     []wire.Decimal `json:"levelVolumes"`
			TakerRial   []wire.Decimal `json:"takerFees"`
			MakerRial   []wire.Decimal `json:"makerFees"`
			TakerTether []wire.Decimal `json:"takerFeesTether"`
			MakerTether []wire.Decimal `json:"makerFeesTether"`
		} `json:"tradingFees"`
	} `json:"nobitex"`
}

type wireNetwork struct {
	Network         string              `json:"network"`
	Name            string              `json:"name"`
	IsDefault       bool                `json:"isDefault"`
	DepositEnable   bool                `json:"depositEnable"`
	WithdrawEnable  bool                `json:"withdrawEnable"`
	MinConfirm      int                 `json:"minConfirm"`
	DepositMin      wire.Decimal        `json:"depositMin"`
	WithdrawMin     wire.GroupedDecimal `json:"withdrawMin"`
	WithdrawMax     wire.GroupedDecimal `json:"withdrawMax"`
	WithdrawFee     wire.GroupedDecimal `json:"withdrawFee"`
	WithdrawStep    wire.Decimal        `json:"withdrawIntegerMultiple"`
	AddressRegex    string              `json:"addressRegex"`
	MemoRegex       string              `json:"memoRegex"`
	ContractAddress string              `json:"contractAddress"`
	Decimals        int                 `json:"decimals"`
}

func (w wireConfig) convert() (*Config, error) {
	if len(w.Coins) == 0 || len(w.Nobitex.All) == 0 || len(w.Nobitex.Active) == 0 {
		return nil, errors.New("the coins or currencies are missing")
	}
	markets, err := w.Nobitex.convert()
	if err != nil {
		return nil, err
	}
	config := &Config{
		Currencies:        w.Nobitex.All,
		ActiveCurrencies:  w.Nobitex.Active,
		TestingCurrencies: w.Nobitex.Testing,
		Coins:             make([]Coin, len(w.Coins)),
		Markets:           markets,
	}
	for i, coin := range w.Coins {
		networks := make([]Network, 0, len(coin.Networks))
		for _, n := range coin.Networks {
			networks = append(networks, Network{
				Network:          n.Network,
				Name:             n.Name,
				IsDefault:        n.IsDefault,
				DepositEnabled:   n.DepositEnable,
				WithdrawEnabled:  n.WithdrawEnable,
				MinConfirmations: n.MinConfirm,
				DepositMin:       string(n.DepositMin),
				WithdrawMin:      string(n.WithdrawMin),
				WithdrawMax:      string(n.WithdrawMax),
				WithdrawFee:      string(n.WithdrawFee),
				WithdrawStep:     string(n.WithdrawStep),
				AddressRegex:     n.AddressRegex,
				MemoRegex:        n.MemoRegex,
				ContractAddress:  n.ContractAddress,
				Decimals:         n.Decimals,
			})
		}
		slices.SortFunc(networks, func(a, b Network) int { return cmp.Compare(a.Network, b.Network) })
		config.Coins[i] = Coin{coin.Coin, coin.Name, string(coin.Scale), string(coin.DisplayPrecision), coin.DefaultNetwork, networks}
	}

	fees, n := w.Nobitex.Fees, len(w.Nobitex.Fees.Volumes)
	if n == 0 || len(fees.TakerRial) != n || len(fees.MakerRial) != n || len(fees.TakerTether) != n || len(fees.MakerTether) != n {
		return nil, errors.New("the fee columns are missing or have different lengths")
	}
	for i, volume := range fees.Volumes {
		config.FeeLevels = append(config.FeeLevels, FeeLevel{
			MinVolume:   string(volume),
			MakerRial:   string(fees.MakerRial[i]),
			TakerRial:   string(fees.TakerRial[i]),
			MakerTether: string(fees.MakerTether[i]),
			TakerTether: string(fees.TakerTether[i]),
		})
	}
	return config, nil
}

// setText and setInt skip zero values.
func setText(q url.Values, key, value string) {
	if value != "" {
		q.Set(key, value)
	}
}

func setInt(q url.Values, key string, value int64) {
	if value != 0 {
		q.Set(key, strconv.FormatInt(value, 10))
	}
}
