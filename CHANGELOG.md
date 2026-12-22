# Changelog

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the versions follow
[Semantic Versioning](https://semver.org/).

## 0.3.0 - 2026-12-22

This version replaces the whole API. Every method now takes a context and returns the data itself, without the `status`
wrapper.

### Breaking changes

Creating a client. API keys are new and recommended:

```go
// before
client, err := nobitex.NewClient(nobitex.ClientOptions{
	Username: user, Password: password, OtpSecret: secret, Remember: "yes", AutoAuth: true, AutoRefresh: true,
})
// after
client, err := nobitex.NewClient(nobitex.Options{APIPublicKey: publicKey, APIPrivateKey: privateKey})
// or
client, err := nobitex.NewClient(nobitex.Options{
	Username: user, Password: password, TOTPSecret: secret, RememberLogin: true, Captcha: solve,
})
```

Reading an order book:

```go
// before
book, err := client.GetOrderBook("BTCUSDT")
price := book.Asks[0][0]
// after
book, err := client.OrderBook(ctx, "BTCUSDT")
price := book.Asks[0].Price
```

Placing an order:

```go
// before
resp, err := client.CreateOrder(types.CreateOrderParams{
	SrcCurrency: "btc", DstCurrency: "usdt", Type: "buy", Execution: "limit", Amount: "0.001", Price: "40000",
	ClientOrderId: "my-order-1",
})
status := resp.Order.Status
// after
order, err := client.PlaceOrder(ctx, nobitex.OrderRequest{
	SrcCurrency: "btc", DstCurrency: "usdt", Side: nobitex.SideBuy, Type: nobitex.OrderTypeLimit, Amount: "0.001", Price: "40000",
	ClientOrderID: "my-order-1",
})
status := order.Status
```

Methods and functions:

| 0.2 | 0.3 |
|---|---|
| `GetNobitexConfig` | `Config`, or `Markets` for the markets only |
| `GetTickers` | `Tickers`, with keys such as `BTCIRT` instead of `btc-rls` |
| `GetOrderBook` | `OrderBook` |
| `GetRecentTrades` | `Trades` |
| `GetWallets` | `Balances`, or `Balance` for one currency |
| `CreateOrder` | `PlaceOrder`, or `PlaceOCO` |
| `CancelOrder` | `CancelOrder(ctx, OrderRef{ID: id})` |
| `CancelOrderBulk` | `CancelOrders`. To cancel everything, set `All` |
| `GetOrdersHistory` | `Orders` |
| `GetOpenOrders` | `OpenOrders` |
| `GetOrderStatus` | `Order` |
| `GetUserTrades` | `MyTrades` |
| `Authenticate` | removed; the client logs in when needed |
| `Request`, `ApiRequest` | removed |
| `utils.GenerateOtpCode` | removed; codes are created for each login |
| `utils.StructToURLParams` | removed |

Options, client fields and constants:

| 0.2 | 0.3 |
|---|---|
| `ClientOptions` | `Options` |
| `ClientOptions.HttpClient` | `Options.HTTPClient` |
| `ClientOptions.Timeout` | `Options.Timeout`, now 10 seconds by default |
| `ClientOptions.BaseUrl` | `Options.BaseURL` |
| `ClientOptions.Username`, `Password` | the same names in `Options` |
| `ClientOptions.OtpSecret` | `Options.TOTPSecret`, only for accounts with two-factor authentication |
| `ClientOptions.OtpCode` | removed; a code is only valid for 30 seconds. Set `TOTPSecret` |
| `ClientOptions.Remember` (`"yes"`) | `Options.RememberLogin` (`true`) |
| `ClientOptions.UserAgent` | `Options.UserAgent`, now optional |
| `ClientOptions.ApiKey` | `Options.Token`, because it was a session token |
| `ClientOptions.AutoAuth`, `AutoRefresh` | removed; both always happen with `Username` and `Password` |
| The fields of `Client` | no longer exported |
| `BaseUrl` constant | `DefaultBaseURL` |

Errors:

| 0.2 | 0.3 |
|---|---|
| `GoNobitexError` | removed |
| `RequestError` | wrapped standard errors, and `DecodeError` for unreadable responses |
| no equivalent | `ErrOutcomeUnknown`, if an order may have been placed, changed or canceled |
| `APIError.Status`, `Detail`, `Fields` | part of `APIError.Message`; the raw response is in `APIError.Body` |
| `APIError.StatusCode`, `Code`, `Message` | the same |

Types of the removed `types` package:

| 0.2 | 0.3 |
|---|---|
| `AuthenticationParams`, `AuthenticationResponse`, `ErrorResponse` | removed |
| `Config`, `Nobitex` | `Config` |
| `GetTickersParams` | `TickersQuery` |
| `Tickers`, `Ticker` | `Ticker` |
| `OrderBook` | `OrderBook`, with a list of `Level` for each side |
| `Trades`, `Trade` | `Trade`; `Volume` is now `Amount`, `Type` is `Side` |
| `GetWalletParams` | `BalancesQuery` |
| `Wallets`, `Wallet` | `Balance` |
| `CreateOrderParams` | `OrderRequest`; `Type` is now `Side`, `Execution` is `Type` |
| `CreateOrderStatus`, `CreateOrderResponse`, `OrderStatus`, `OrderStatusResponse` | `Order` |
| `CancelOrderParams`, `GetOrderStatusParams` | `OrderRef` |
| `CancelOrderBulkParams` | `CancelOrdersRequest` |
| `CancelOrderResponse` | `Order` |
| `GetOrdersListParams` | `OrdersQuery` |
| `OrdersListResponse`, `OrderStatusList` | `OrderPage` |
| `GetUserTradesParams` | `TradesQuery` |
| `UserTrades`, `UserTradeResponse` | `TradePage` and `MyTrade` |

Go 1.26 or later is required.

### Added

- API keys: requests are signed with Ed25519.
- `Markets`, `OrderBooks`, `Depth` and `Candles` for market data.
- Stop, OCO and exit orders, `ReplaceOrder` and `EditExitOrder`.
- Paging and all documented filters for orders and trades.
- The `stream` package for live data over WebSocket. `OnSubscribe` tells when a channel is active, which is the time to load
  a snapshot over REST.
- Retries for reads, a default timeout, a size limit for responses, and errors that work with `errors.Is`.
- Checks of order values before anything is sent.
- `ErrOutcomeUnknown` tells a lost response from a rejected order. `CancelOrders` also returns it when it failed after some
  orders may have been canceled. `DecodeError.OrderID` has the id of an order whose response is incomplete or
  contradicts itself.
- `CodeDuplicateClientOrderID` and `CodeDuplicateOrder`, after which an earlier order probably exists.
- Clients and options hide credentials when they are printed, logged or written as JSON.

### Fixed

- A client can be created without credentials, and with a token only. Before, `NewClient` always needed a TOTP secret.
- Canceling an order by its id works. The id was sent in a field that Nobitex does not read.
- A failure that Nobitex sends with HTTP status 200 is an error. Before, a rejected order or cancel looked successful.
- Lists of orders are no longer empty, and orders in lists have an id and a status. The order history contains all
  orders instead of the open ones.
- The list of your trades can be read. Before, it always failed.
- Filters for wallets and trades are sent with their correct names.
- Every login uses a new TOTP code. Concurrent calls share one login, also when it fails.
- Credentials are never sent to the target of a redirect.
- Errors no longer lose the status when the response is an HTML page.
