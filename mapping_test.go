package nobitex

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/darhelm/go-nobitex/internal/wire"
)

// publicPayload says how a public response is decoded, and which of its keys are
// left out on purpose.
type publicPayload struct {
	path   string
	wire   any
	ignore map[string]string // regular expression for the key path: reason
}

var publicPayloads = map[string]publicPayload{
	"orderbook.json":  {"/v3/orderbook/BTCUSDT", wire.Book[Level]{}, envelope},
	"orderbooks.json": {"/v3/orderbook/all", map[string]wire.Book[Level]{}, envelope},
	"depth.json":      {"/v2/depth/BTCUSDT", wire.Book[Level]{}, envelope},
	"trades.json":     {"/v2/trades/BTCUSDT", wireTrades{}, envelope},
	"stats.json": {"/market/stats", wireStats{}, map[string]string{
		`status`: "envelope",
		`global`: "always {\"binance\": {}}",
	}},
	"candles.json": {"/market/udf/history?symbol=BTCIRT&resolution=D&countback=5", wireCandles{}, nil},
	"options.json": {"/v2/options", wireConfig{}, map[string]string{
		`status`:   "envelope",
		`features`: "switches of the Nobitex apps",
		`coins\.(ucid|stdName|hideDepositWithdraw|delist)`:                                                                  "display data of the Nobitex apps",
		`coins\.networkList\..*\.(coin|beta|withdrawCreationEnabled|memoRequired)`:                                          "repeats another field, or is a detail of withdrawals",
		`coins\.networkList\..*\.(confirmationDepositMin|detectionDepositMin|depositInfo|depositFee|depositMax)`:            "details of deposits, which are out of scope",
		`nobitex\.(currencyDisclaimers|xchangeCurrencies|topCurrencies|xchangeTestingCurrencies|indexFunds|userLevelNames)`: "display data of the Nobitex apps",
		`nobitex\.(withdrawLimits|depositLimits)(WithIdentifiedMobile)?`:                                                    "limits of deposits and withdrawals, which are out of scope",
		`nobitex\.(giftCard|JibitPIP|vandarDepositId|shetabFee|directDebitFee|coBankFee|coBankWithdrawFee|coBankLimits)`:    "bank fees and limits, which are out of scope",
		`nobitex\.(directDebitMinDeposit|rialDepositGatewayLimit|rialWithdrawConfigs|internalTransfer)`:                     "bank fees and limits, which are out of scope",
	}},
}

var envelope = map[string]string{`status`: "envelope"}

// checkMapping fails for every key in data that no field of the wire type reads.
func checkMapping(t *testing.T, p publicPayload, data []byte) {
	t.Helper()
	var payload any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, reflect.New(reflect.TypeOf(p.wire)).Interface()); err != nil && p.path != "/v3/orderbook/all" {
		t.Errorf("%s: %v", p.path, err) // "status" is not a book, OrderBooks removes it
	}
	unread := map[string]bool{}
	findUnread(payload, reflect.TypeOf(p.wire), "", unread)
	for path := range unread {
		known := false
		for pattern := range p.ignore {
			known = known || regexp.MustCompile(`^(?:`+pattern+`)$`).MatchString(path)
		}
		if !known {
			t.Errorf("%s: nothing reads %q", p.path, path)
		}
	}
}

var unmarshaler = reflect.TypeFor[json.Unmarshaler]()

func findUnread(value any, typ reflect.Type, path string, unread map[string]bool) {
	if reflect.PointerTo(typ).Implements(unmarshaler) {
		return // checks its own input
	}
	join := func(key string) string { return strings.TrimPrefix(path+"."+key, ".") }
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			findUnread(item, typ.Elem(), path, unread)
		}
	case map[string]any:
		for key, item := range value {
			if typ.Kind() == reflect.Map {
				findUnread(item, typ.Elem(), join(key), unread)
				continue
			}
			field := slices.IndexFunc(reflect.VisibleFields(typ), func(f reflect.StructField) bool { return f.Tag.Get("json") == key })
			if field < 0 {
				unread[join(key)] = true
				continue
			}
			findUnread(item, reflect.VisibleFields(typ)[field].Type, join(key), unread)
		}
	}
}

func TestFixtureMapping(t *testing.T) {
	for name, p := range publicPayloads {
		checkMapping(t, p, []byte(fixture(t, name)))
	}
}
