// Package wire reads the formats Nobitex uses for numbers, times and order books.
package wire

import (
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

// Millis and Seconds read Unix times sent as a number or a string. Timestamp
// reads RFC 3339. For all three, null becomes the zero time.
type (
	Millis    struct{ time.Time }
	Seconds   struct{ time.Time }
	Timestamp struct{ time.Time }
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
	if string(data) == "null" {
		ts.Time = time.Time{}
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, unquote(string(data)))
	if err != nil {
		return fmt.Errorf("%.40s is not an RFC 3339 time", data)
	}
	ts.Time = t.UTC()
	return nil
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
