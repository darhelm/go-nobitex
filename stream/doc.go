// Package stream receives live data from the Nobitex WebSocket: order books,
// trades, candles, tickers, and the orders and trades of a user.
//
// Create a Client with New, add subscriptions, then call Connect:
//
//	c, err := stream.New(stream.Options{OnError: func(err error) { log.Print(err) }})
//	if err != nil {
//		return err
//	}
//	defer c.Close()
//	_, err = c.SubscribeTrades("BTCIRT", func(t nobitex.Trade) { fmt.Println(t.Price) })
//	if err != nil {
//		return err
//	}
//	return c.Connect(ctx)
//
// All handlers and callbacks of a Client run one at a time, and messages are
// handled in the order they arrive. Handlers must be quick: while one runs, the
// client cannot answer the pings of the server, which closes the connection
// after about 8 seconds. Handlers may call Close, Unsubscribe and the Subscribe
// methods, but not Connect.
//
// A lost connection is restored, and its subscriptions continue after the last
// message that arrived. If the server no longer has all messages in between, or
// keeps none for the channel, OnError gets ErrMessagesLost.
//
// See https://apidocs.nobitex.ir/websocket/websocket-connection.
package stream
