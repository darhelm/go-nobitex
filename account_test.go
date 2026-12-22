package nobitex

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestBalances(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok","wallets":[
		{"id":107447210,"currency":"rls","balance":"1.1441779893","blockedBalance":"0","activeBalance":"1.1441779893","rialBalance":1,"rialBalanceSell":1},
		{"id":506224224,"currency":"usdt","balance":"4.8925987345","blockedBalance":"1.5","activeBalance":"3.3925987345","rialBalance":12747861,"rialBalanceSell":12748106}]}`)
	balances, err := c.Balances(t.Context(), BalancesQuery{})
	if err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "POST", "/users/wallets/list", `{"includeDepositAddresses":false}`)
	equal(t, balances, []Balance{
		{WalletID: 107447210, Currency: "rls", Total: "1.1441779893", Blocked: "0", Available: "1.1441779893", RialValue: "1"},
		{WalletID: 506224224, Currency: "usdt", Total: "4.8925987345", Blocked: "1.5", Available: "3.3925987345", RialValue: "12747861"},
	})
	if _, err := c.Balances(t.Context(), BalancesQuery{WalletType: TradeTypeMargin}); err != nil {
		t.Fatal(err)
	}
	srv.last(t).check(t, "POST", "/users/wallets/list", `{"type":"margin","includeDepositAddresses":false}`)
}

func TestBalance(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok","balance":"0.00000001"}`)
	balance, err := c.Balance(t.Context(), "btc")
	if err != nil || balance != "0.00000001" {
		t.Errorf("got %q, %v", balance, err)
	}
	srv.last(t).check(t, "POST", "/users/wallets/balance", `{"currency":"btc"}`)
	if _, err := c.Balance(t.Context(), ""); err == nil || srv.count() != 1 {
		t.Errorf("empty currency: err = %v, %d requests", err, srv.count())
	}
}

func TestWebSocketCredentials(t *testing.T) {
	c, srv := servePrivate(t, `{"status":"ok","token":"a.b.c","profile":{"email":"user@example.com","websocketAuthParam":"param1"}}`)
	token, err := c.WebSocketToken(t.Context())
	if err != nil || token != "a.b.c" {
		t.Errorf("got %q, %v", token, err)
	}
	srv.last(t).check(t, "GET", "/auth/ws/token/", "")
	param, err := c.WebSocketAuthParam(t.Context())
	if err != nil || param != "param1" {
		t.Errorf("got %q, %v", param, err)
	}
	srv.last(t).check(t, "GET", "/users/profile", "")

	// Unreadable answers must not put a token or personal data in the error.
	c, _ = servePrivate(t, `{"status":"ok","token":{"secret":"s3cret"},"profile":["s3cret"]}`)
	for _, call := range []func(context.Context) (string, error){c.WebSocketToken, c.WebSocketAuthParam} {
		_, err := call(t.Context())
		var decodeErr *DecodeError
		if !errors.As(err, &decodeErr) || len(decodeErr.Body) != 0 || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("err = %v", err)
		}
	}
}
