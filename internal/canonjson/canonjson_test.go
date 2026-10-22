package canonjson

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"
)

func TestCanonicalize(t *testing.T) {
	for in, want := range map[string]string{
		`{"b":1,"a":2}`:                     `{"a":2,"b":1}`,
		" { \"a\" : [ 1 , 2 ] }\n":          `{"a":[1,2]}`,
		`{"z":{"y":1,"x":[{"d":1,"c":2}]}}`: `{"z":{"x":[{"c":2,"d":1}],"y":1}}`,
		`1.0`:                               `1`,
		`1.50`:                              `1.5`,
		`1e3`:                               `1000`,
		`1E-2`:                              `0.01`,
		`-0`:                                `0`,
		`-0.0`:                              `0`,
		`0.0001`:                            `0.0001`,
		`123456789012345678901234567890.5`:  `123456789012345678901234567890.5`,
		`"a<b>&c"`:                          `"a<b>&c"`,
		`"tab\there"`:                       `"tab\there"`,
		`[true,false,null]`:                 `[true,false,null]`,
		`{"a":1,"a":2}`:                     `{"a":2}`,
		`{}`:                                `{}`,
		`[]`:                                `[]`,
	} {
		got, err := Canonicalize([]byte(in))
		require.NoError(t, err, in)
		assert.Equal(t, want, string(got), in)
	}
}

// A JSON \u escape and the literal character are the same text.
func TestCanonicalizeUnicodeEscapes(t *testing.T) {
	// Built from pieces so no tool turns the escapes into literals.
	in := `"` + `\` + `u00e9` + `\` + `u00E9` + "é" + `"`
	got, err := Canonicalize([]byte(in))
	require.NoError(t, err)
	assert.Equal(t, "\"ééé\"", string(got))
	assert.Equal(t, 8, len(got), "three 2-byte characters plus quotes")
}

func TestCanonicalizeRejects(t *testing.T) {
	for name, in := range map[string]string{
		"empty":          ``,
		"not json":       `{`,
		"trailing data":  `{} {}`,
		"nul in value":   `{"a":"x\u0000y"}`,
		"nul in key":     `{"a\u0000":1}`,
		"huge exponent":  `1e1001`,
		"tiny exponent":  `1e-1001`,
		"nested huge":    `{"a":[1e5000]}`,
		"trailing comma": `[1,]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Canonicalize([]byte(in))
			require.ErrorIs(t, err, ErrInvalid)
		})
	}
}

func TestMarshalTypedValues(t *testing.T) {
	got, err := Marshal(map[string]any{
		"amount": decimal.RequireFromString("12.3400"),
		"count":  int64(-7),
		"n":      json.Number("2.50"),
	})
	require.NoError(t, err)
	assert.Equal(t, `{"amount":12.34,"count":-7,"n":2.5}`, string(got))

	_, err = Marshal(map[string]any{"f": 1.5})
	require.ErrorIs(t, err, ErrInvalid, "floats are never accepted (MR-1)")
}

func TestFormatTime(t *testing.T) {
	plus2 := time.FixedZone("", 2*3600)
	a := time.Date(2026, 10, 22, 11, 14, 3, 123456789, plus2)
	b := time.Date(2026, 10, 22, 9, 14, 3, 123456000, time.UTC)
	assert.Equal(t, "2026-10-22T09:14:03.123456Z", FormatTime(a))
	assert.Equal(t, FormatTime(a), FormatTime(b), "same instant, same text")
	assert.Equal(t, "2026-10-22T09:14:03.000000Z", FormatTime(b.Truncate(time.Second)))
}

// Canonical output is a fixed point, and re-encoding the same content in a
// different layout never changes it.
func TestCanonicalizeIsStable(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		v := genValue(t, 0)
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		indented, err := json.MarshalIndent(v, "", "   ")
		require.NoError(t, err)

		a, err := Canonicalize(raw)
		require.NoError(t, err)
		b, err := Canonicalize(indented)
		require.NoError(t, err)
		again, err := Canonicalize(a)
		require.NoError(t, err)

		assert.Equal(t, string(a), string(b))
		assert.Equal(t, string(a), string(again))
	})
}

func genValue(t *rapid.T, depth int) any {
	kinds := 4
	if depth < 3 {
		kinds = 6
	}
	switch rapid.IntRange(0, kinds-1).Draw(t, "kind") {
	case 0:
		return nil
	case 1:
		return rapid.Bool().Draw(t, "bool")
	case 2:
		return json.Number(decimal.New(rapid.Int64().Draw(t, "coef"), rapid.Int32Range(-20, 20).Draw(t, "exp")).String())
	case 3:
		return rapid.StringMatching(`[^\x00]{0,8}`).Draw(t, "str")
	case 4:
		n := rapid.IntRange(0, 4).Draw(t, "len")
		arr := make([]any, n)
		for i := range arr {
			arr[i] = genValue(t, depth+1)
		}
		return arr
	default:
		n := rapid.IntRange(0, 4).Draw(t, "len")
		obj := make(map[string]any, n)
		for range n {
			obj[rapid.StringMatching(`[a-z]{1,4}`).Draw(t, "key")] = genValue(t, depth+1)
		}
		return obj
	}
}
