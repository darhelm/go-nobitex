package stream_test

import (
	"context"
	"fmt"
	"log"
	"os/signal"
	"syscall"

	"github.com/darhelm/go-nobitex"
	"github.com/darhelm/go-nobitex/stream"
)

func Example() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	client, err := stream.New(stream.Options{
		OnError: func(err error) { log.Print(err) },
		OnDisconnect: func(e *stream.DisconnectError) {
			log.Print(e)
			if e.Final { // the client has given up
				stop()
			}
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	_, err = client.SubscribeOrderBook("BTCIRT", func(b nobitex.OrderBook) {
		if len(b.Bids) > 0 && len(b.Asks) > 0 {
			fmt.Println(b.Bids[0].Price, b.Asks[0].Price)
		}
	})
	if err != nil {
		log.Print(err)
		return
	}
	if err := client.Connect(ctx); err != nil {
		log.Print(err)
		return
	}
	<-ctx.Done()
}
