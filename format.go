package nobitex

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
)

const hidden = "[hidden]"

type plainOptions Options // without the methods

func (o Options) redacted() plainOptions {
	for _, secret := range []*string{&o.APIPublicKey, &o.APIPrivateKey, &o.Token, &o.Username, &o.Password, &o.TOTPSecret} {
		if *secret != "" {
			*secret = hidden
		}
	}
	if u, err := url.Parse(o.BaseURL); err != nil || u.User != nil || strings.ContainsAny(o.BaseURL, "@?#") {
		o.BaseURL = hidden // NewClient rejects it, but it can hold a password
	}
	return plainOptions(o)
}

// Format implements fmt.Formatter. It hides all credentials.
func (o Options) Format(f fmt.State, verb rune) {
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, verb), o.redacted())
}

// MarshalJSON implements json.Marshaler. It hides all credentials, and leaves out
// HTTPClient and Captcha.
func (o Options) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		plainOptions
		HTTPClient any `json:",omitempty"`
		Captcha    any `json:",omitempty"`
	}{plainOptions: o.redacted()})
}

// LogValue implements slog.LogValuer. It hides all credentials.
func (o Options) LogValue() slog.Value { return slog.StringValue(fmt.Sprintf("%+v", o)) }

// Format implements fmt.Formatter. It shows the server address only.
func (c Client) Format(f fmt.State, _ rune) { _, _ = fmt.Fprintf(f, "nobitex.Client{%s}", c.baseURL) }

// LogValue implements slog.LogValuer. It shows the server address only.
func (c Client) LogValue() slog.Value { return slog.StringValue(fmt.Sprint(c)) }
