# Examples

Each function is complete apart from its imports. `client` comes from `nobitex.NewClient`, with credentials for everything
but market data.

## Market data

Print the last price of every open rial market:

```go
func printPrices(ctx context.Context, client *nobitex.Client) error {
	tickers, err := client.Tickers(ctx, nobitex.TickersQuery{DstCurrencies: []string{"rls"}})
	if err != nil {
		return err
	}
	for symbol, t := range tickers {
		if !t.IsClosed {
			fmt.Println(symbol, t.Latest, t.DayChange+"%")
		}
	}
	return nil
}
```

Read the daily candles of the last 30 days:

```go
func dailyCandles(ctx context.Context, client *nobitex.Client) ([]nobitex.Candle, error) {
	return client.Candles(ctx, "BTCIRT", "D", nobitex.CandlesQuery{From: time.Now().AddDate(0, 0, -30)})
}
```

Calculate with exact numbers:

```go
func levelValue(level nobitex.Level) (*big.Rat, error) {
	price, ok1 := new(big.Rat).SetString(level.Price)
	amount, ok2 := new(big.Rat).SetString(level.Amount)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("invalid level %+v", level)
	}
	return price.Mul(price, amount), nil
}
```

## Place an order

Use a new client order ID for every order, so that you can find the order again if the response gets lost:

```go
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
```

If `buy` returns an error that matches `ErrOutcomeUnknown`, check your orders yourself before you call it again, and then use
the same ID. Nobitex rejects an ID only while an order with it is open, so a second call can still buy twice. An error of the
second call is about the second request only, so the first order can still exist.

Buy with a take profit and a stop loss:

```go
func buyWithExit(ctx context.Context, client *nobitex.Client) (*nobitex.Order, error) {
	return client.PlaceOrder(ctx, nobitex.OrderRequest{
		SrcCurrency: "btc", DstCurrency: "usdt", Side: nobitex.SideBuy, Type: nobitex.OrderTypeLimit,
		Amount: "0.001", Price: "40000",
		ExitOrder: &nobitex.ExitOrder{Price: "44000", StopPrice: "38000", StopLimitPrice: "37900"},
	})
}
```

## Cancel orders

```go
func cancelOld(ctx context.Context, client *nobitex.Client, id int64) error {
	if _, err := client.CancelOrder(ctx, nobitex.OrderRef{ID: id}); err != nil {
		return err
	}
	// All spot orders in one market that are older than an hour.
	return client.CancelOrders(ctx, nobitex.CancelOrdersRequest{
		SrcCurrency: "btc", DstCurrency: "usdt", TradeType: nobitex.TradeTypeSpot, OlderThan: time.Hour,
	})
}
```

## List orders

Read all pages:

```go
func doneOrders(ctx context.Context, client *nobitex.Client) ([]nobitex.Order, error) {
	var orders []nobitex.Order
	for page := 1; ; page++ {
		result, err := client.Orders(ctx, nobitex.OrdersQuery{Status: nobitex.OrdersDone, Page: page})
		if err != nil {
			return nil, err
		}
		orders = append(orders, result.Orders...)
		if !result.HasNext {
			return orders, nil
		}
	}
}
```

## Balances

```go
func printBalances(ctx context.Context, client *nobitex.Client) error {
	balances, err := client.Balances(ctx, nobitex.BalancesQuery{})
	if err != nil {
		return err
	}
	for _, b := range balances {
		fmt.Println(b.Currency, "available:", b.Available, "blocked:", b.Blocked)
	}
	return nil
}
```

## Time limits

The context limits a call as a whole, with its retries. `Options.Timeout` limits each attempt.

```go
func quickTrades(client *nobitex.Client) ([]nobitex.Trade, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	trades, err := client.Trades(ctx, "BTCIRT")
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("Nobitex is slow: %w", err)
	}
	return trades, err
}
```

## Follow your orders

```go
func followOrders(ctx context.Context, client *nobitex.Client) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	live, err := stream.New(stream.Options{
		API:     client,
		OnError: func(err error) { log.Print(err) },
		OnDisconnect: func(e *stream.DisconnectError) {
			if e.Final { // the client has given up
				stop(e)
			}
		},
	})
	if err != nil {
		return err
	}
	defer live.Close()
	_, err = live.SubscribeMyOrders(ctx, func(o stream.OrderUpdate) {
		if o.Status == stream.OrderFailed {
			fmt.Println("rejected:", o.ClientOrderID, o.Code)
			return
		}
		fmt.Println(o.OrderID, o.Symbol, o.Status, o.FilledAmount)
	})
	if err != nil {
		return err
	}
	if err := live.Connect(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	return context.Cause(ctx)
}
```
