// Package stream receives live data from the Nobitex WebSocket: order books,
// trades, candles, tickers, and the orders and trades of a user.
//
// Create a Client with New, add subscriptions, then call Connect:
//
//	ctx, stop := context.WithCancelCause(ctx)
//	defer stop(nil)
//	c, err := stream.New(stream.Options{
//		OnError: func(err error) { log.Print(err) },
//		OnDisconnect: func(e *stream.DisconnectError) {
//			if e.Final { // the client has given up
//				stop(e)
//			}
//		},
//	})
//	if err != nil {
//		return err
//	}
//	defer c.Close()
//	_, err = c.SubscribeTrades("BTCIRT", func(t nobitex.Trade) { fmt.Println(t.Price) })
//	if err != nil {
//		return err
//	}
//	if err := c.Connect(ctx); err != nil {
//		return err
//	}
//	<-ctx.Done()
//	return context.Cause(ctx)
//
// All handlers and callbacks of a Client run one at a time, in the order in
// which things happened. A slow one does not harm the connection, but the
// others wait for it, and their data gets old. If 10,000 messages wait, the
// client stops reading until there is room, and the connection can be lost.
// Handlers may call Close, Unsubscribe and the Subscribe methods.
//
// A lost connection is restored, and its subscriptions continue after the last
// message that arrived. If the server no longer has all messages in between, or
// keeps none for the channel, OnError gets ErrMessagesLost.
//
// The client gives up if the server refuses it for good, for example because the
// API key is no longer valid. OnDisconnect gets a DisconnectError with Final set,
// and OnError may get nothing. The client is then closed, so create a new one to
// go on. The server can also end a single subscription: then OnError gets a
// ChannelError with Final set.
//
// The server sends no snapshot. To start from a complete state, subscribe, then
// load it over REST when Options.OnSubscribe is called. A snapshot loaded earlier
// can miss a change. The messages wait meanwhile and can be older than the
// snapshot, so compare the times. If you have many channels, load in goroutines.
// OnSubscribe is called again after each reconnection, and directly after OnError
// got ErrMessagesLost. Then the state must be loaded again.
//
// See https://apidocs.nobitex.ir/websocket/websocket-connection.
package stream
