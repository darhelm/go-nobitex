package nobitex

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestFormattingHidesCredentials(t *testing.T) {
	secrets := []string{docsPublicKey, docsPrivateKey, "s3cret-token", "user@example.com", "hunter2", rfcSecret, "url-password"}
	for name, opts := range map[string]Options{
		"api key": {APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey},
		"token":   {Token: "s3cret-token"},
		"login":   {Username: "user@example.com", Password: "hunter2", TOTPSecret: rfcSecret},
	} {
		c, err := NewClient(opts)
		if err != nil {
			t.Fatal(err)
		}
		withURL := opts
		withURL.BaseURL = "https://me:url-password@example.com"
		badURL := opts
		badURL.BaseURL = "://me:url-password@%"
		for _, v := range []any{opts, &opts, withURL, badURL, c, *c, []any{opts, c}, struct {
			O Options
			C *Client
		}{opts, c}} {
			var out bytes.Buffer
			for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
				fmt.Fprintf(&out, format+"\n", v)
			}
			slog.New(slog.NewTextHandler(&out, nil)).Info("m", "v", v)
			slog.New(slog.NewJSONHandler(&out, nil)).Info("m", "v", v)
			for _, secret := range secrets {
				if strings.Contains(out.String(), secret) || strings.Contains(out.String(), fmt.Sprintf("%x", secret)) {
					t.Errorf("%s: %T shows %q:\n%s", name, v, secret, out.String())
				}
			}
		}
	}
	if got := fmt.Sprintf("%+v", Options{Token: "s3cret-token", UserAgent: "MyBot"}); !strings.Contains(got, "MyBot") || !strings.Contains(got, "Token:[hidden]") {
		t.Errorf("got %s", got)
	}
	if got := fmt.Sprint(newTestClient(t, Options{})); got != "nobitex.Client{https://apiv2.nobitex.ir}" {
		t.Errorf("got %s", got)
	}
}
