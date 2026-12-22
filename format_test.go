package nobitex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

func TestNestedValuesHideCredentials(t *testing.T) {
	secrets := []string{docsPublicKey, docsPrivateKey, "s3cret-token", "user@example.com", "hunter2", rfcSecret, "url-password"}
	for name, opts := range map[string]Options{
		"api key": {APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey},
		"token":   {Token: "s3cret-token"},
		"login": {Username: "user@example.com", Password: "hunter2", TOTPSecret: rfcSecret, HTTPClient: http.DefaultClient,
			Captcha: func(context.Context) (Captcha, error) { return Captcha{}, nil }},
	} {
		c, err := NewClient(opts)
		if err != nil {
			t.Fatal(err)
		}
		type config struct {
			Name    string
			Options Options
			Pointer *Options
			Client  *Client
		}
		opts.BaseURL = "https://me:url-password@example.com"
		v := config{"MyBot", opts, &opts, c}
		data, err := json.Marshal(v)
		if err != nil || !bytes.Contains(data, []byte("MyBot")) {
			t.Errorf("%s: %s, %v", name, data, err)
		}
		var out bytes.Buffer
		out.Write(data)
		slog.New(slog.NewJSONHandler(&out, nil)).Info("m", "config", v, "pointer", &v, "map", map[string]any{"o": opts})
		slog.New(slog.NewTextHandler(&out, nil)).Info("m", "config", v)
		// fmt cannot call methods of a value in an unexported field.
		bot := struct {
			client Client
			ptr    *Client
		}{*c, c}
		fmt.Fprintf(&out, "%v %+v %#v %s", bot, bot, bot, bot)
		if strings.Contains(out.String(), "ERROR") {
			t.Errorf("%s: %s", name, out.String())
		}
		for _, secret := range secrets {
			if strings.Contains(out.String(), secret) {
				t.Errorf("%s: shows %q:\n%s", name, secret, out.String())
			}
		}
	}
}

func TestOptionsAsJSON(t *testing.T) {
	var opts Options
	if err := json.Unmarshal([]byte(`{"Token":"t","MaxRetries":5,"Timeout":1000,"UserAgent":"MyBot"}`), &opts); err != nil ||
		opts.Token != "t" || opts.MaxRetries != 5 || opts.Timeout != 1000 {
		t.Errorf("got %+v, %v", opts, err)
	}
	data, err := json.Marshal(opts)
	want := `{"BaseURL":"","Timeout":1000,"UserAgent":"MyBot","MaxRetries":5,"APIPublicKey":"","APIPrivateKey":"","Token":"[hidden]","Username":"","Password":"","TOTPSecret":"","RememberLogin":false}`
	if err != nil || string(data) != want {
		t.Errorf("got %s, %v", data, err)
	}
}

func TestFormattingHidesBadURLs(t *testing.T) {
	for _, bad := range []string{"https://s3cret@a", "https://s3cret:x@a", "u:s3cret@a", "u:s3cret@a:443/x", "s3cret@a", "//u:s3cret@a", "https:/u:s3cret@a",
		"https://u:s3cret%40a", "https://a/#s3cret", "https://a?token=s3cret", "://u:s3cret", "https://u:s3cret", "https://a/u:s3cret@b", "s3cret"} {
		opts := Options{BaseURL: bad}
		if _, err := NewClient(opts); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: err = %v", bad, err)
		}
		data, err := json.Marshal(opts)
		if err != nil {
			t.Error(err)
		}
		out := bytes.NewBuffer(data)
		fmt.Fprintf(out, "%v %+v %#v %s %q", opts, opts, opts, &opts, opts)
		slog.New(slog.NewJSONHandler(out, nil)).Info("m", "v", opts)
		if strings.Contains(out.String(), "s3cret") {
			t.Errorf("%s: %s", bad, out)
		}
	}
	if got := fmt.Sprintf("%+v", Options{BaseURL: TestnetBaseURL + "/"}); !strings.Contains(got, TestnetBaseURL) {
		t.Errorf("got %s", got)
	}
	if got := fmt.Sprintf("%+v", Options{}); strings.Contains(got, "hidden") {
		t.Errorf("got %s", got)
	}
}

func TestHiddenCredentialsAreRefused(t *testing.T) {
	for name, opts := range map[string]Options{
		"APIPublicKey": {APIPublicKey: docsPublicKey, APIPrivateKey: docsPrivateKey},
		"Token":        {Token: "t"},
		"Username":     {Username: "u", Password: "p", TOTPSecret: rfcSecret},
	} {
		data, err := json.Marshal(opts)
		if err != nil {
			t.Fatal(err)
		}
		var read Options
		if err := json.Unmarshal(data, &read); err != nil {
			t.Fatal(err)
		}
		if _, err := NewClient(read); err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "[hidden]") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for name, opts := range map[string]Options{
		"APIPrivateKey": {APIPublicKey: docsPublicKey, APIPrivateKey: "[hidden]"},
		"Password":      {Username: "u", Password: "[hidden]"},
		"TOTPSecret":    {Username: "u", Password: "p", TOTPSecret: "[hidden]"},
	} {
		if _, err := NewClient(opts); err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "[hidden]") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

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
