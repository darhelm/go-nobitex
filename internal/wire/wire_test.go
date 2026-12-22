package wire

import (
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"
)

type level = struct{ Price, Amount string }

func TestDecimalText(t *testing.T) {
	for in, want := range map[string]string{
		`44930.52`:                     "44930.52",
		`"44930.52"`:                   "44930.52",
		`13525099999.0`:                "13525099999.0",
		`"0.00000001"`:                 "0.00000001",
		`13144015921`:                  "13144015921",
		`1e-8`:                         "0.00000001",
		`"0E-10"`:                      "0.0000000000",
		`1.25E+3`:                      "1250",
		`-12.5e-1`:                     "-1.25",
		`1.5e0`:                        "1.5",
		`0.001e2`:                      "0.1",
		`"-2.85"`:                      "-2.85",
		`null`:                         "",
		`123456789.123456789123456789`: "123456789.123456789123456789",
	} {
		var d Decimal
		if err := json.Unmarshal([]byte(in), &d); err != nil || string(d) != want {
			t.Errorf("%s: got %q, %v, want %q", in, d, err, want)
		}
	}
}

func TestBadDecimalIsError(t *testing.T) {
	for _, in := range []string{`"abc"`, `{}`, `[]`, `true`, `""`, `" 1"`, `"1,000"`, `"NaN"`, `"Infinity"`, `"0x10"`,
		`"1."`, `".5"`, `"--1"`, `"1e"`, `"+1"`, `"-"`, `1e999999999`, `"1e-999999999"`, `"\u0031"`, `"1_000"`, `"۱۲"`} {
		var d Decimal
		if err := json.Unmarshal([]byte(in), &d); err == nil {
			t.Errorf("%s: got %q, want an error", in, d)
		}
	}
}

func TestOptionalDecimalAllowsEmpty(t *testing.T) {
	var d OptionalDecimal
	if err := json.Unmarshal([]byte(`""`), &d); err != nil || d != "" {
		t.Errorf("got %q, %v", d, err)
	}
	if err := json.Unmarshal([]byte(`"abc"`), &d); err == nil {
		t.Error("abc: want an error")
	}
}

func TestGroupedDecimal(t *testing.T) {
	for in, want := range map[string]string{`"4_000_0.00000000"`: "40000.00000000", `"12.5"`: "12.5", `7`: "7", `null`: ""} {
		var d GroupedDecimal
		if err := json.Unmarshal([]byte(in), &d); err != nil || string(d) != want {
			t.Errorf("%s: got %q, %v, want %q", in, d, err, want)
		}
	}
	for _, in := range []string{`"_1"`, `"1_"`, `"1__0"`, `"1_.5"`, `"_"`, `"1,000"`, `""`} {
		var d GroupedDecimal
		if err := json.Unmarshal([]byte(in), &d); err == nil {
			t.Errorf("%s: got %q, want an error", in, d)
		}
	}
}

func FuzzDecimal(f *testing.F) {
	for _, seed := range []string{`1`, `"0E-10"`, `-1.5e3`, `"abc"`, `null`, `1e-8`, `"1."`, `""`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		var d Decimal
		if json.Unmarshal([]byte(in), &d) != nil {
			return
		}
		text := strings.TrimSpace(in)
		if d == "" {
			if text != "null" {
				t.Fatalf("%s silently became empty", in)
			}
			return
		}
		if strings.ContainsAny(string(d), "eE") {
			t.Fatalf("%s became %q, which has an exponent", in, d)
		}
		want, ok := new(big.Rat).SetString(strings.Trim(text, `"`))
		got, ok2 := new(big.Rat).SetString(string(d))
		if !ok || !ok2 || got.Cmp(want) != 0 {
			t.Fatalf("%s became %q", in, d)
		}
	})
}

func TestTimeFormats(t *testing.T) {
	want := time.Date(2026, 12, 22, 0, 1, 49, 972e6, time.UTC)
	for _, in := range []string{`1797897709972`, `"1797897709972"`} {
		var m Millis
		if err := json.Unmarshal([]byte(in), &m); err != nil || !m.Equal(want) || m.Location() != time.UTC {
			t.Errorf("%s: got %v, %v", in, m.Time, err)
		}
	}
	var s Seconds
	if err := json.Unmarshal([]byte(`1797897709`), &s); err != nil || !s.Equal(want.Truncate(time.Second)) {
		t.Errorf("seconds: got %v, %v", s.Time, err)
	}
	var ts Timestamp
	if err := json.Unmarshal([]byte(`"2018-11-28T11:36:13.592827+00:00"`), &ts); err != nil ||
		!ts.Equal(time.Date(2018, 11, 28, 11, 36, 13, 592827000, time.UTC)) || ts.Location() != time.UTC {
		t.Errorf("timestamp: got %v, %v", ts.Time, err)
	}

	var loose LooseMillis
	if err := json.Unmarshal([]byte(`1797897709972`), &loose); err != nil || !loose.Equal(want) {
		t.Errorf("loose: got %v, %v", loose.Time, err)
	}

	bad := []string{`"abc"`, `1.5`, `""`, `{}`, `true`, `"2018-11-28"`, `99999999999999999999`}
	for _, in := range append(bad, `null`) {
		loose, ts := LooseMillis{want}, Timestamp{want}
		err := errors.Join(json.Unmarshal([]byte(in), &loose), json.Unmarshal([]byte(in), &ts))
		if err != nil || !loose.IsZero() || !ts.IsZero() {
			t.Errorf("%s: got %v and %v, %v", in, loose, ts, err)
		}
	}
	m, s := Millis{want}, Seconds{want}
	for name, target := range map[string]interface{ IsZero() bool }{"millis": &m, "seconds": &s} {
		if err := target.(json.Unmarshaler).UnmarshalJSON([]byte(`null`)); err != nil || !target.IsZero() {
			t.Errorf("%s: null gave %v, %v", name, target, err)
		}
		for _, in := range bad {
			if err := json.Unmarshal([]byte(in), target); err == nil {
				t.Errorf("%s: %s: want an error", name, in)
			}
		}
	}
}

func TestLevels(t *testing.T) {
	for in, want := range map[string][]level{
		`[]`: {},
		`[["44979","0.121794"],["44980","0.000028"]]`: {{"44979", "0.121794"}, {"44980", "0.000028"}},
		" [ [ \"1\" ,\n\"2\" ] , [ 3.50 , 4e-8 ] ] ":  {{"1", "2"}, {"3.50", "0.00000004"}},
	} {
		var l Levels[level]
		if err := json.Unmarshal([]byte(in), &l); err != nil || !slices.Equal(l, want) || l == nil {
			t.Errorf("%s: got %v, %v", in, l, err)
		}
	}
}

func TestBadPriceIsError(t *testing.T) {
	for _, in := range []string{`null`, `{}`, `"x"`, `[["abc","1"]]`, `[["1",""]]`, `[[null,"1"]]`, `[["1"]]`, `[["1","2","3"]]`,
		`[[]]`, `[null]`, `["1","2"]`, `[{"price":"1"}]`, `[["1",["2"]]]`, `[["1,2","3"]]`, `[["1]","3"]]`, `[["\"","3"]]`} {
		var l Levels[level]
		if err := json.Unmarshal([]byte(in), &l); err == nil {
			t.Errorf("%s: got %v, want an error", in, l)
		}
	}
}

// FuzzLevels compares the hand-written parser with encoding/json.
func FuzzLevels(f *testing.F) {
	for _, seed := range []string{`[]`, `[["1","2"]]`, `[[1,2],["3","4e-2"]]`, `[["1"]]`, `null`, `[["a","b"]]`, `[[ "1" , "2" ] ]`, `[["1","2"],null]`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		var got Levels[level]
		err := json.Unmarshal([]byte(in), &got)

		var reference [][]Decimal
		refErr := json.Unmarshal([]byte(in), &reference)
		valid := refErr == nil && reference != nil
		for _, pair := range reference {
			valid = valid && len(pair) == 2 && pair[0] != "" && pair[1] != ""
		}
		if valid != (err == nil) {
			t.Fatalf("%s: err = %v, reference = %v, %v", in, err, reference, refErr)
		}
		if err != nil {
			return
		}
		if len(got) != len(reference) {
			t.Fatalf("%s: %d levels, want %d", in, len(got), len(reference))
		}
		for i, level := range got {
			if level.Price != string(reference[i][0]) || level.Amount != string(reference[i][1]) {
				t.Fatalf("%s: level %d = %v, want %v", in, i, level, reference[i])
			}
		}
	})
}
