# go-nobitex

An unofficial Go client for the REST and WebSocket APIs of the [Nobitex](https://nobitex.ir) exchange.

[![Go Reference](https://pkg.go.dev/badge/github.com/darhelm/go-nobitex.svg)](https://pkg.go.dev/github.com/darhelm/go-nobitex)
[![CI](https://github.com/darhelm/go-nobitex/actions/workflows/ci.yml/badge.svg)](https://github.com/darhelm/go-nobitex/actions/workflows/ci.yml)
[![Licence: MIT](https://img.shields.io/badge/licence-MIT-blue.svg)](LICENSE)

## Install

```sh
go get github.com/darhelm/go-nobitex
```

It needs Go 1.26 or later. To move from version 0.2, see the [changelog](CHANGELOG.md).

## Quick start

Market data needs no credentials.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/darhelm/go-nobitex"
)

func main() {
	client, err := nobitex.NewClient(nobitex.Options{})
	if err != nil {
		log.Fatal(err)
	}
	book, err := client.OrderBook(context.Background(), "BTCIRT")
	if err != nil {
		log.Fatal(err)
	}
	if len(book.Bids) > 0 && len(book.Asks) > 0 {
		fmt.Println("best bid:", book.Bids[0].Price, "best ask:", book.Asks[0].Price)
	}
}
```

[EXAMPLES.md](EXAMPLES.md) has more.

## Authentication

Balances and orders need credentials. Use an API key if you can. You create it in the Nobitex user panel, with the
permission `READ` for balances and lists, and `TRADE` for orders:

```go
client, err := nobitex.NewClient(nobitex.Options{
	APIPublicKey:  os.Getenv("NOBITEX_PUBLIC_KEY"),
	APIPrivateKey: os.Getenv("NOBITEX_PRIVATE_KEY"),
})
```

The client signs private requests with the private key, which never leaves your machine. The clock of the machine
must be right within 30 seconds.

There are two other ways. Set only one of the three:

- `Token` sends an existing session token. It lasts for 4 hours or 30 days, and the client cannot renew it.
- `Username` and `Password` log in when needed, and again when the token expires. Set `TOTPSecret` if the account uses
  two-factor authentication. Nobitex documents that every login needs a solved captcha, so set `Captcha` to a function
  that returns the answer. Without it, expect the login to be rejected. After a failed login, the client waits 30 seconds
  before the next one.

## Endpoints

| Method | HTTP endpoint | Auth | Description |
|---|---|---|---|
| `Markets` | `GET /v2/options` | No | All markets with their price and amount steps |
| `Config` | `GET /v2/options` | No | Currencies, coins, networks, markets and fees |
| `OrderBook` | `GET /v3/orderbook/{symbol}` | No | Order book of one market |
| `OrderBooks` | `GET /v3/orderbook/all` | No | Order books of all markets |
| `Depth` | `GET /v2/depth/{symbol}` | No | Wider order book with cumulative amounts |
| `Trades` | `GET /v2/trades/{symbol}` | No | Latest trades of a market |
| `Tickers` | `GET /market/stats` | No | Prices and 24-hour statistics |
| `Candles` | `GET /market/udf/history` | No | Price history of a market |
| `Balances` | `POST /users/wallets/list` | `READ` | Balances of one wallet type, `spot` by default |
| `Balance` | `POST /users/wallets/balance` | `READ` | Balance of one currency |
| `PlaceOrder` | `POST /market/orders/add` | `TRADE` | Place a limit, market or stop order |
| `PlaceOCO` | `POST /market/orders/add` | `TRADE` | Place a pair of orders of which one is filled |
| `ReplaceOrder` | `POST /market/orders/replace` | `TRADE` | Cancel an order and place a new one |
| `EditExitOrder` | `POST /market/orders/edit-exit-orders` | `TRADE` | Change the take profit and stop loss of an order |
| `CancelOrder` | `POST /market/orders/update-status` | `TRADE` | Cancel one order |
| `CancelOrders` | `POST /market/orders/cancel-old` | `TRADE` | Cancel all orders that match a filter |
| `Order` | `POST /market/orders/status` | `READ` | One of your orders |
| `OpenOrders` | `GET /market/orders/list` | `READ` | Your open orders |
| `Orders` | `GET /market/orders/list` | `READ` | All your orders, with filters |
| `MyTrades` | `GET /market/trades/list` | `READ` | Your trades of the last 180 days |
| `WebSocketToken` | `GET /auth/ws/token/` | `READ` | Token for a private stream; `stream` calls it for you |
| `WebSocketAuthParam` | `GET /users/profile` | `READ` | Name of your private channels; `stream` calls it for you |

## Stream

The `stream` package receives live data over WebSocket.

```go
ctx, stop := context.WithCancelCause(ctx)
defer stop(nil)
client, err := stream.New(stream.Options{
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
defer client.Close()
_, err = client.SubscribeTrades("BTCIRT", func(t nobitex.Trade) { fmt.Println(t.Price, t.Amount) })
if err != nil {
	return err
}
if err := client.Connect(ctx); err != nil {
	return err
}
<-ctx.Done()
return context.Cause(ctx)
```

| Method | Channel | Auth | Description |
|---|---|---|---|
| `SubscribeOrderBook` | `public:orderbook-{symbol}` | No | Best 24 levels, complete each time |
| `SubscribeOrderBookDepth` | `public:orderbook-{symbol}-{levels}-{interval}ms` | No | 5 or 24 levels, every 100 ms or 1 s, selected markets |
| `SubscribeTrades` | `public:trades-{symbol}` | No | Trades of a market |
| `SubscribeCandles` | `public:candle-{symbol}-{resolution}` | No | Current candle, about every 10 seconds |
| `SubscribeTicker` | `public:market-stats-{symbol}` | No | Statistics of a market |
| `SubscribeTickers` | `public:market-stats-all` | No | Statistics of all markets |
| `SubscribeMyOrders` | `private:orders#{param}` | `READ` | Changes of your orders |
| `SubscribeMyTrades` | `private:trades#{param}` | `READ` | Your trades |

- **Private channels.** Set `Options.API` to a `*nobitex.Client` with credentials.
- **Reconnecting.** The client reconnects by itself and asks for the messages it missed. If they are gone, or the channel
  keeps none, `OnError` gets `ErrMessagesLost`.
- **Giving up.** If the server refuses the client for good, for example because the API key is no longer valid, the client
  closes itself. `OnDisconnect` gets the reason with `Final` set, and `OnError` may get nothing. Then stop, or create a new
  client. If the server ends a single subscription, `OnError` gets a `*stream.ChannelError` with `Final` set.
- **First connection.** `Connect` tries once and returns the error. After that the client is closed, so create a new one.
- **First message.** The server sends no snapshot when you subscribe. Data arrives with the next change. Subscribe, then
  load the order book over REST when `OnSubscribe` is called. A snapshot loaded earlier can miss a change. The messages wait
  meanwhile, so skip those with an `UpdatedAt` before that of the snapshot. With many channels, load in goroutines.
- **Snapshot after a gap.** `OnSubscribe` is called again after every reconnection. If messages were lost, `OnError` gets
  `ErrMessagesLost` just before that, and you must load the order book again.
- **Unknown markets.** The server accepts a subscription to a market that does not exist and sends nothing.
- **Handlers.** All handlers and callbacks run one at a time and in order. A slow one does not harm the connection, but the
  others wait for it, and their data gets old. If 10,000 messages wait, the client stops reading until there is room, and
  the connection can be lost.
- **Limits.** Nobitex allows 450 channels per connection.

## Configuration

`nobitex.Options`, besides the credentials:

| Field | Default | Description |
|---|---|---|
| `BaseURL` | `https://apiv2.nobitex.ir` | Server address. `TestnetBaseURL` is the test network |
| `HTTPClient` | own client | Client for all requests, for example with a proxy |
| `Timeout` | 10 s | Limit for each attempt. Ignored if `HTTPClient` is set |
| `UserAgent` | `go-nobitex-<version>` | Name of your program, sent as `TraderBot/<name>` |
| `MaxRetries` | 2 | Retries of a failed read. Negative means none |
| `RememberLogin` | `false` | Ask for a 30-day token when logging in |

Reads are retried after network errors, HTTP 429 and HTTP 5xx, with growing delays. If Nobitex asks to wait for more than
30 seconds, the error is returned at once. Orders, cancels and logins are never retried. Every method takes a context,
which also ends the retries.

`stream.Options`:

| Field | Default | Description |
|---|---|---|
| `URL` | `wss://ws.nobitex.ir/connection/websocket` | Server address. `TestnetURL` is the test network |
| `API` | none | REST client with credentials, for the private channels |
| `DialContext` | standard dialer | Opens the TCP connection |
| `OnConnect` | none | Called after every connection |
| `OnDisconnect` | none | Called when a connection is lost. With `Final` set, the client has given up |
| `OnSubscribe` | none | Called with the channel each time the server has confirmed a subscription |
| `OnError` | none | Receives failed reconnections and token refreshes, rejected subscriptions, unreadable or lost messages |

## Error handling

```go
_, err := client.Balances(ctx, nobitex.BalancesQuery{})
var apiErr *nobitex.APIError
switch {
case errors.Is(err, nobitex.ErrUnauthorized):
	fmt.Println("check the API key and its permissions")
case errors.As(err, &apiErr):
	fmt.Println(apiErr.StatusCode, apiErr.Code, apiErr.Message)
case err != nil:
	fmt.Println("no usable response:", err)
}
```

`errors.Is` also works with `ErrOutcomeUnknown`, `ErrRateLimited`, `ErrNotFound`, `ErrNoCredentials` and the context errors.
A `*nobitex.DecodeError` means that a response is incomplete, unreadable or contradicts itself.

### When an order may exist

An error of `PlaceOrder` that matches `ErrOutcomeUnknown` does not tell whether the order was placed. This happens after a
timeout, a network error, HTTP 3xx, 408 or 5xx, and an unreadable or contradictory response. Any other error means that this
request placed no order. It says nothing about an order that you sent before.

1. If the error is a `*nobitex.DecodeError` with an `OrderID`, read the order with `Order` and that ID.
2. Otherwise search `Orders` for your `ClientOrderID`, with the status `OrdersAll` and the market of the order. Use a new
   context, because the old one may have ended.
3. Do not search with `Order` and the `ClientOrderID`. Nobitex looks among open orders only, so an order that was filled at
   once is "not found".
4. One search without a result is no proof, because the order can appear later. Search again after a few seconds.
5. If you then send the order again, use the same `ClientOrderID`. An error of the second request does not mean that there is
   no order. After the codes `CodeDuplicateClientOrderID` and `CodeDuplicateOrder` the first order probably exists, so search
   for it again. After other errors it can exist too, for example if it blocks the balance that the second one needs.

After an error of `CancelOrders` that matches `ErrOutcomeUnknown`, some orders may be canceled and others not. This can also
be a failure that Nobitex reports itself. Read `OpenOrders` to see what is left.

Nobitex does not fully protect you from placing an order twice. It rejects a `ClientOrderID` only while an order with it is
open, and an equal order only within 10 seconds. [EXAMPLES.md](EXAMPLES.md#place-an-order) has the code.

## Notes

- **Units.** Prices in rial markets are in rials, not tomans. The currency code of the rial is `rls`.
- **Symbols.** Market data uses symbols such as `BTCIRT` and `BTCUSDT`, in capital letters and without a dash. Orders use
  currency codes such as `btc` and `rls`. `Symbol("btc", "rls")` converts them.
- **Numbers.** Prices and amounts are strings with the exact digits. An empty string means no value.
- **Rate limits.** Per minute: order book and depth 300, trades and candles 60, statistics 20, order status 300, cancel 90,
  bulk cancel, order list and trade list 30, balances 20. New orders: 300 in 10 minutes.
- **Fees.** The fee of a buy is in the source currency, and that of a sell in the quote currency.
- **Duplicate orders.** Nobitex rejects an equal order within 10 seconds, unless `AllowDuplicate` is set.
- **Logging.** `Client` and the `Options` of both packages hide credentials when you print, log or marshal them. Go cannot do
  that for `Options` in an unexported field of your own struct, so do not print such a struct. A struct that embeds
  `Options` loses its other fields in the output, so use a named field. `NewClient` refuses options that were read back from
  such JSON, because their credentials are gone.

The live API differs from the official docs in these points:

- `Depth` gets the lowest bid first. The client turns the list around, so that the best bid is first, as in `OrderBook`.
- `/v2/options` writes some limits of the rial with underscores, such as `"4_000_0.00000000"`. The client removes them.
- The WebSocket server waits 8 seconds for the answer to a ping, not 20.

The private methods follow the docs and are tested against a local server only, not against a real account. Margin trading,
withdrawals, deposits and the management of API keys are not covered.

## Development

```sh
go test -race ./...            # needs no network
go test -tags live -v ./...    # reads public data from Nobitex
```

The live tests need a network from which Nobitex can be reached.

## Licence

[MIT](LICENSE)
