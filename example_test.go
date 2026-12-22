package nobitex_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/darhelm/go-nobitex"
)

func ExampleNewClient() {
	// The two parts of an API key from the Nobitex user panel.
	client, err := nobitex.NewClient(nobitex.Options{
		APIPublicKey:  os.Getenv("NOBITEX_PUBLIC_KEY"),
		APIPrivateKey: os.Getenv("NOBITEX_PRIVATE_KEY"),
		UserAgent:     "MyBot-1.0",
	})
	if err != nil {
		log.Fatal(err)
	}
	_ = client
}

func ExampleSymbol() {
	fmt.Println(nobitex.Symbol("btc", "rls"))
	fmt.Println(nobitex.Symbol("btc", "usdt"))
	// Output:
	// BTCIRT
	// BTCUSDT
}

func ExampleClient_OrderBook() {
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

func ExampleClient_Candles() {
	client, err := nobitex.NewClient(nobitex.Options{})
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	candles, err := client.Candles(ctx, "BTCUSDT", "60", nobitex.CandlesQuery{Limit: 24})
	if err != nil {
		log.Fatal(err)
	}
	for _, c := range candles {
		fmt.Println(c.Time, c.Close)
	}
}

func ExampleClient_PlaceOrder() {
	var client *nobitex.Client // with credentials

	order, err := client.PlaceOrder(context.Background(), nobitex.OrderRequest{
		SrcCurrency:   "btc",
		DstCurrency:   "usdt",
		Side:          nobitex.SideBuy,
		Type:          nobitex.OrderTypeLimit,
		Amount:        "0.001",
		Price:         "40000",
		ClientOrderID: "my-order-1",
	})
	switch {
	case errors.Is(err, nobitex.ErrOutcomeUnknown):
		// Search Orders for the ClientOrderID, see EXAMPLES.md.
		fmt.Println("the order may exist:", err)
	case err != nil:
		fmt.Println("this request placed no order:", err)
	default:
		fmt.Println("placed:", order.ID, order.Status)
	}
}

func ExampleClient_CancelOrder() {
	var client *nobitex.Client // with credentials

	order, err := client.CancelOrder(context.Background(), nobitex.OrderRef{ClientOrderID: "my-order-1"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("filled before the cancel:", order.MatchedAmount)
}
