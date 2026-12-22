package nobitex

import (
	"fmt"
	"log/slog"
	"net/url"
	"strings"
)

const hidden = "[hidden]"

// Format implements fmt.Formatter. It hides all credentials.
func (o Options) Format(f fmt.State, verb rune) {
	type plain Options // without this method
	for _, secret := range []*string{&o.APIPublicKey, &o.APIPrivateKey, &o.Token, &o.Username, &o.Password, &o.TOTPSecret} {
		if *secret != "" {
			*secret = hidden
		}
	}
	if u, err := url.Parse(o.BaseURL); err != nil || u.User != nil || strings.ContainsAny(o.BaseURL, "@?#") {
		o.BaseURL = hidden // NewClient rejects it, but it can hold a password
	}
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, verb), plain(o))
}

// LogValue implements slog.LogValuer. It hides all credentials.
func (o Options) LogValue() slog.Value { return slog.StringValue(fmt.Sprintf("%+v", o)) }

// Format implements fmt.Formatter. It shows the server address only.
func (c Client) Format(f fmt.State, _ rune) { _, _ = fmt.Fprintf(f, "nobitex.Client{%s}", c.baseURL) }

// LogValue implements slog.LogValuer. It shows the server address only.
func (c Client) LogValue() slog.Value { return slog.StringValue(fmt.Sprint(c)) }
