// Package wire reads the formats Nobitex uses for numbers, times and order books.
package wire

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Decimal reads a JSON number, or a string that holds one, and keeps its digits.
// Exponents are written out. null becomes "".
type Decimal string

func (d *Decimal) UnmarshalJSON(data []byte) error {
	s := string(data)
	if s == "null" {
		*d = ""
		return nil
	}
	text, err := parseDecimal(unquote(s))
	if err != nil {
		return err
	}
	*d = Decimal(text)
	return nil
}

// OptionalDecimal is a Decimal that Nobitex also sends as "".
type OptionalDecimal string

func (d *OptionalDecimal) UnmarshalJSON(data []byte) error {
	if string(data) == `""` {
		*d = ""
		return nil
	}
	return (*Decimal)(d).UnmarshalJSON(data)
}

// GroupedDecimal is a Decimal that can have single underscores between digits,
// as in "4_000_0.00000000". They are removed.
type GroupedDecimal string

func (d *GroupedDecimal) UnmarshalJSON(data []byte) error {
	isDigit := func(i int) bool { return i >= 0 && i < len(data) && data[i] >= '0' && data[i] <= '9' }
	for i, b := range data {
		if b == '_' && !(isDigit(i-1) && isDigit(i+1)) {
			return notANumber(string(data))
		}
	}
	return (*Decimal)(d).UnmarshalJSON(bytes.ReplaceAll(data, []byte("_"), nil))
}

func unquote(s string) string {
	if len(s) >= 2 && s[0] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func digits(s string) (n int) {
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}

// parseDecimal checks that s is a number and returns it without an exponent.
func parseDecimal(s string) (string, error) {
	rest := strings.TrimPrefix(s, "-")
	whole := rest[:digits(rest)]
	rest = rest[len(whole):]
	fraction, hasPoint := "", false
	if rest, hasPoint = strings.CutPrefix(rest, "."); hasPoint {
		fraction = rest[:digits(rest)]
		rest = rest[len(fraction):]
	}
	if whole == "" || hasPoint && fraction == "" {
		return "", notANumber(s)
	}
	if rest == "" {
		return s, nil
	}

	if rest[0] != 'e' && rest[0] != 'E' {
		return "", notANumber(s)
	}
	exponent, err := strconv.Atoi(rest[1:])
	if err != nil || exponent < -100 || exponent > 100 {
		return "", notANumber(s)
	}
	switch {
	case exponent >= len(fraction):
		whole += fraction + strings.Repeat("0", exponent-len(fraction))
		fraction = ""
	case exponent >= 0:
		whole, fraction = whole+fraction[:exponent], fraction[exponent:]
	default:
		whole = strings.Repeat("0", max(0, 1-exponent-len(whole))) + whole
		split := len(whole) + exponent
		whole, fraction = whole[:split], whole[split:]+fraction
	}
	if whole = strings.TrimLeft(whole, "0"); whole == "" {
		whole = "0"
	}
	if strings.HasPrefix(s, "-") {
		whole = "-" + whole
	}
	if fraction != "" {
		whole += "." + fraction
	}
	return whole, nil
}

func notANumber(s string) error {
	if len(s) > 40 {
		s = s[:40] + "..."
	}
	return fmt.Errorf("%q is not a number", s)
}

// Millis and Seconds read Unix times sent as a number or a string, and null as
// the zero time.
//
// Timestamp reads RFC 3339, and LooseMillis is like Millis. Both are for times that
// only inform: anything else becomes the zero time, because one odd time must not
// make a list of orders unreadable.
type (
	Millis      struct{ time.Time }
	Seconds     struct{ time.Time }
	Timestamp   struct{ time.Time }
	LooseMillis struct{ time.Time }
)

func (m *Millis) UnmarshalJSON(data []byte) error {
	return readUnix(&m.Time, data, time.UnixMilli)
}

func (s *Seconds) UnmarshalJSON(data []byte) error {
	return readUnix(&s.Time, data, func(n int64) time.Time { return time.Unix(n, 0) })
}

func readUnix(t *time.Time, data []byte, convert func(int64) time.Time) error {
	if string(data) == "null" {
		*t = time.Time{}
		return nil
	}
	n, err := strconv.ParseInt(unquote(string(data)), 10, 64)
	if err != nil {
		return fmt.Errorf("%.40s is not a Unix time", data)
	}
	*t = convert(n).UTC()
	return nil
}

func (ts *Timestamp) UnmarshalJSON(data []byte) error {
	t, _ := time.Parse(time.RFC3339Nano, unquote(string(data))) // zero if it fails
	ts.Time = t.UTC()
	return nil
}

func (m *LooseMillis) UnmarshalJSON(data []byte) error {
	m.Time = time.Time{}
	_ = readUnix(&m.Time, data, time.UnixMilli)
	return nil
}

// Flag reads a field that has a different meaning when it is missing than when it
// is false.
func Flag(name string, value *bool) (bool, error) {
	if value == nil {
		return false, fmt.Errorf("%s is missing", name)
	}
	return *value, nil
}

// Levels reads [[price, amount], ...]. It is nil only if the field was missing.
//
// The parser is written by hand because order books are the largest and most
// frequent responses. It relies on encoding/json to pass only valid JSON.
type Levels[L ~struct{ Price, Amount string }] []L

var errLevels = errors.New("an order book side is not a list of [price, amount]")

func (l *Levels[L]) UnmarshalJSON(data []byte) error {
	s := string(data) // one copy that all levels share
	i := 0
	next := func() byte { // skips space and returns the next byte without using it
		for i < len(s) && (s[i] == ' ' || s[i] == '\n' || s[i] == '\t' || s[i] == '\r') {
			i++
		}
		if i == len(s) {
			return 0
		}
		return s[i]
	}
	take := func(b byte) bool {
		if next() != b {
			return false
		}
		i++
		return true
	}
	number := func() (string, error) {
		quoted := take('"')
		start := i
		for i < len(s) && strings.IndexByte("\",[]{} \n\t\r", s[i]) < 0 {
			i++
		}
		text := s[start:i]
		if quoted {
			if i == len(s) || s[i] != '"' {
				return "", errLevels
			}
			i++
		}
		return parseDecimal(text)
	}

	if !take('[') {
		return errLevels
	}
	out := make([]L, 0, strings.Count(s, "[")-1)
	for next() != ']' {
		if len(out) > 0 && !take(',') {
			return errLevels
		}
		if !take('[') {
			return errLevels
		}
		price, err := number()
		if err != nil {
			return err
		}
		if !take(',') {
			return errLevels
		}
		amount, err := number()
		if err != nil {
			return err
		}
		if !take(']') {
			return errLevels
		}
		out = append(out, L{price, amount})
	}
	*l = out
	return nil
}

// Book is an order book, sent by REST and by the WebSocket.
type Book[L ~struct{ Price, Amount string }] struct {
	Bids           Levels[L]       `json:"bids"`
	Asks           Levels[L]       `json:"asks"`
	LastTradePrice OptionalDecimal `json:"lastTradePrice"`
	LastUpdate     Millis          `json:"lastUpdate"`
}

// Check reports a missing side, which must not look like an empty one.
func (b *Book[L]) Check() error {
	if b.Bids == nil || b.Asks == nil {
		return errors.New("the order book has no bids or asks field")
	}
	return nil
}

// Ticker is the statistics of one market, sent by REST and by the WebSocket.
type Ticker struct {
	IsClosed     *bool   `json:"isClosed"`
	ClosedReason string  `json:"isClosedReason"`
	BestSell     Decimal `json:"bestSell"`
	BestBuy      Decimal `json:"bestBuy"`
	VolumeSrc    Decimal `json:"volumeSrc"`
	VolumeDst    Decimal `json:"volumeDst"`
	Latest       Decimal `json:"latest"`
	Mark         Decimal `json:"mark"`
	DayLow       Decimal `json:"dayLow"`
	DayHigh      Decimal `json:"dayHigh"`
	DayOpen      Decimal `json:"dayOpen"`
	DayClose     Decimal `json:"dayClose"`
	DayChange    Decimal `json:"dayChange"`
}

// Symbol joins two currency codes to a market symbol: btc and rls to BTCIRT.
func Symbol(src, dst string) string {
	if dst = strings.ToUpper(dst); dst == "RLS" {
		dst = "IRT"
	}
	return strings.ToUpper(src) + dst
}

// PairSymbol converts a pair such as "btc-rls" or "BTC-RLS" to a symbol.
func PairSymbol(pair string) (string, error) {
	i := strings.LastIndexByte(pair, '-')
	if i <= 0 || i == len(pair)-1 {
		return "", fmt.Errorf("%.40q is not a market", pair)
	}
	return Symbol(pair[:i], pair[i+1:]), nil
}

// Side converts "Buy" or "buy" to "buy", and the same for sell.
func Side(s string) (string, error) {
	switch s = strings.ToLower(s); s {
	case "buy", "sell":
		return s, nil
	}
	return "", fmt.Errorf("%.40q is not a side", s)
}

// Require returns an error for the first empty value. Its arguments are pairs of
// a field name and a value.
func Require(pairs ...string) error {
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			return fmt.Errorf("%s is missing", pairs[i])
		}
	}
	return nil
}

// OrderType converts "StopLimit" to "stop_limit", and so on. The WebSocket and
// REST responses use the first form, requests use the second.
func OrderType(s string) string {
	var out strings.Builder
	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			out.WriteByte('_')
		}
		out.WriteRune(r)
	}
	return strings.ToLower(out.String())
}

// OrderPrice is a Decimal that is "market" for market orders, which becomes "".
type OrderPrice string

func (p *OrderPrice) UnmarshalJSON(data []byte) error {
	if string(data) == `"market"` {
		*p = ""
		return nil
	}
	return (*Decimal)(p).UnmarshalJSON(data)
}
