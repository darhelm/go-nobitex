// Package nobitex is an unofficial client for the REST API of the Nobitex
// cryptocurrency exchange. The package stream has live data over WebSocket.
//
// Public market data needs no credentials:
//
//	client, err := nobitex.NewClient(nobitex.Options{})
//	if err != nil {
//		return err
//	}
//	book, err := client.OrderBook(ctx, "BTCIRT")
//
// Prices and amounts are strings that hold the exact digits of the exchange.
// Prices in rial markets, such as BTCIRT, are in rials and not in tomans.
//
// Failures reported by Nobitex are an *APIError. Reads are repeated after
// temporary failures, orders and cancels never are.
//
// See https://apidocs.nobitex.ir.
package nobitex
