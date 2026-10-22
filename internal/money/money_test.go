package money

import (
	"math"
	"math/big"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"
)

func rat(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		panic(s)
	}
	return r
}

// MR-3: round half to even.
func TestRoundHalfEven(t *testing.T) {
	for in, want := range map[string]int64{
		"0": 0, "0.4": 0, "0.5": 0, "0.6": 1,
		"1.5": 2, "2.5": 2, "3.5": 4, "2.49999": 2, "2.50001": 3,
		"-0.5": 0, "-1.5": -2, "-2.5": -2, "-2.6": -3, "-0.4": 0,
		"7/2": 4, "5/2": 2, "1/3": 0, "2/3": 1, "-7/2": -4,
	} {
		assert.Equal(t, want, RoundHalfEven(rat(in)).Int64(), in)
	}
}

func TestToMinor(t *testing.T) {
	usd, _ := Lookup("USD")
	jpy, _ := Lookup("JPY")
	bhd, _ := Lookup("BHD")

	for _, c := range []struct {
		cur  Currency
		in   string
		want int64
	}{
		{usd, "0.125", 12},
		{usd, "0.135", 14},
		{usd, "14500", 1450000},
		{usd, "-0.125", -12},
		{jpy, "100.5", 100},
		{jpy, "101.5", 102},
		{bhd, "1.2345", 1234},
		{bhd, "1.2355", 1236},
	} {
		got, err := c.cur.ToMinor(rat(c.in))
		require.NoError(t, err)
		assert.Equal(t, c.want, got, "%s %s", c.cur.Code, c.in)
	}

	_, err := usd.ToMinor(new(big.Rat).SetInt64(math.MaxInt64))
	require.ErrorIs(t, err, ErrOverflow)
}

func TestLookup(t *testing.T) {
	for code, exp := range map[string]int{"USD": 2, "EUR": 2, "JPY": 0, "KRW": 0, "BHD": 3, "KWD": 3, "CLF": 4} {
		c, ok := Lookup(code)
		require.True(t, ok, code)
		assert.Equal(t, exp, c.Exponent, code)
	}
	for _, code := range []string{"usd", "XAU", "XDR", "ABC", ""} {
		_, ok := Lookup(code)
		assert.False(t, ok, code)
	}
}

func TestMinorToMajor(t *testing.T) {
	usd, _ := Lookup("USD")
	assert.Equal(t, rat("14500"), usd.MinorToMajor(1450000))
	assert.Equal(t, rat("-0.05"), usd.MinorToMajor(-5))
}

// Rounding is monotonic, and never moves a value by more than half a unit.
func TestRoundHalfEvenProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := big.NewRat(rapid.Int64Range(-1e12, 1e12).Draw(t, "a"), rapid.Int64Range(1, 1e6).Draw(t, "ad"))
		b := big.NewRat(rapid.Int64Range(-1e12, 1e12).Draw(t, "b"), rapid.Int64Range(1, 1e6).Draw(t, "bd"))
		if a.Cmp(b) > 0 {
			a, b = b, a
		}
		ra, rb := RoundHalfEven(a), RoundHalfEven(b)
		if ra.Cmp(rb) > 0 {
			t.Fatalf("not monotonic: %s -> %s, %s -> %s", a, ra, b, rb)
		}
		diff := new(big.Rat).Sub(new(big.Rat).SetInt(ra), a)
		if diff.Abs(diff).Cmp(big.NewRat(1, 2)) > 0 {
			t.Fatalf("%s rounded to %s: error over 1/2", a, ra)
		}
	})
}
