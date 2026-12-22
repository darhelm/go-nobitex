package nobitex

import (
	"cmp"
	"context"
	"errors"
	"net/http"

	"github.com/darhelm/go-nobitex/internal/wire"
)

// Balance is the balance of one wallet.
type Balance struct {
	WalletID  int64
	Currency  string // such as "btc"
	Total     string
	Blocked   string // held by open orders
	Available string
	RialValue string // estimate by Nobitex, can be empty
}

// BalancesQuery selects wallets.
type BalancesQuery struct {
	// WalletType is TradeTypeSpot (the default), TradeTypeMargin, TradeTypeCredit
	// or TradeTypeDebit.
	WalletType string
}

// read is a private request that changes nothing, so it can be repeated.
func read(path string, body any) request {
	return request{method: http.MethodPost, path: path, body: body, private: true, retry: true}
}

// Balances returns the balances of all wallets of one type.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/user_data/%D9%84%DB%8C%D8%B3%D8%AA-%DA%A9%DB%8C%D9%81-%D9%BE%D9%88%D9%84-%D9%87%D8%A7%DB%8C-%DA%A9%D8%A7%D8%B1%D8%A8%D8%B1
func (c *Client) Balances(ctx context.Context, q BalancesQuery) ([]Balance, error) {
	body := struct {
		Type      string `json:"type,omitempty"`
		Addresses bool   `json:"includeDepositAddresses"`
	}{Type: q.WalletType}
	return fetch(ctx, c, "Balances", read("/users/wallets/list", body), func(w struct {
		Wallets []struct {
			ID       int64        `json:"id"`
			Currency string       `json:"currency"`
			Total    wire.Decimal `json:"balance"`
			Blocked  wire.Decimal `json:"blockedBalance"`
			Active   wire.Decimal `json:"activeBalance"`
			Rial     wire.Decimal `json:"rialBalance"`
		} `json:"wallets"`
	}) ([]Balance, error) {
		if w.Wallets == nil {
			return nil, errors.New("wallets is missing")
		}
		balances := make([]Balance, len(w.Wallets))
		for i, v := range w.Wallets {
			b := Balance{v.ID, v.Currency, string(v.Total), string(v.Blocked), string(v.Active), string(v.Rial)}
			err := wire.Require("currency", b.Currency, "balance", b.Total, "blockedBalance", b.Blocked, "activeBalance", b.Available)
			if err != nil {
				return nil, err
			}
			balances[i] = b
		}
		return balances, nil
	})
}

// Balance returns the total balance of the spot wallet of one currency, such as
// "btc".
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/user_data/%D8%AF%D8%B1%DB%8C%D8%A7%D9%81%D8%AA-%D9%85%D9%88%D8%AC%D9%88%D8%AF%DB%8C-%DB%8C%DA%A9-%DA%A9%DB%8C%D9%81-%D9%BE%D9%88%D9%84
func (c *Client) Balance(ctx context.Context, currency string) (string, error) {
	if currency == "" {
		return "", invalid("Balance", "the currency is empty")
	}
	r := read("/users/wallets/balance", map[string]string{"currency": currency})
	return fetch(ctx, c, "Balance", r, func(w struct {
		Balance wire.Decimal `json:"balance"`
	}) (string, error) {
		return string(w.Balance), wire.Require("balance", string(w.Balance))
	})
}

// WebSocketToken returns a token for a private WebSocket connection. It is valid
// for 20 minutes. The stream package calls it when needed.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/websocket/get-websocket-token
func (c *Client) WebSocketToken(ctx context.Context) (string, error) {
	r := request{method: http.MethodGet, path: "/auth/ws/token/", private: true, retry: true, sensitive: true}
	return fetch(ctx, c, "WebSocketToken", r, func(w struct {
		Token string `json:"token"`
	}) (string, error) {
		return w.Token, wire.Require("token", w.Token)
	})
}

// WebSocketAuthParam returns the last part of the names of the private WebSocket
// channels. It never changes for a user. The stream package calls it when needed.
//
// See the [Nobitex docs].
//
// [Nobitex docs]: https://apidocs.nobitex.ir/websocket/get-websocket-token
func (c *Client) WebSocketAuthParam(ctx context.Context) (string, error) {
	type param struct {
		Value string `json:"websocketAuthParam"`
	}
	r := request{method: http.MethodGet, path: "/users/profile", private: true, retry: true, sensitive: true}
	return fetch(ctx, c, "WebSocketAuthParam", r, func(w struct {
		param
		Profile param `json:"profile"`
	}) (string, error) {
		// The docs do not say which of the two objects has it.
		value := cmp.Or(w.Profile.Value, w.Value)
		return value, wire.Require("websocketAuthParam", value)
	})
}
