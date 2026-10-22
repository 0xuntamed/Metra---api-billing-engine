// Package money holds currencies and the one rounding rule for amounts
// (MR-1, MR-3). It is pure: no I/O, no clock.
package money

import (
	"errors"
	"math/big"
)

// Currency is an ISO 4217 currency and the number of digits of its minor
// unit: 2 for USD (cents), 0 for JPY, 3 for BHD.
type Currency struct {
	Code     string
	Exponent int
}

// ErrOverflow means an amount does not fit int64 minor units.
var ErrOverflow = errors.New("money: amount overflows int64 minor units")

// Lookup returns the currency for an ISO 4217 code, such as "USD".
func Lookup(code string) (Currency, bool) {
	exp, ok := exponents[code]
	if !ok {
		return Currency{}, false
	}
	return Currency{Code: code, Exponent: exp}, true
}

// ToMinor converts an exact amount in major units to integer minor units,
// rounding half to even (banker's rounding, MR-3): 0.125 USD is 12 cents and
// 0.135 USD is 14 cents. Callers round once per invoice line.
func (c Currency) ToMinor(major *big.Rat) (int64, error) {
	scaled := new(big.Rat).Mul(major, new(big.Rat).SetInt(pow10(c.Exponent)))
	n := RoundHalfEven(scaled)
	if !n.IsInt64() {
		return 0, ErrOverflow
	}
	return n.Int64(), nil
}

// MinorToMajor returns minor units as an exact amount in major units.
func (c Currency) MinorToMajor(minor int64) *big.Rat {
	return new(big.Rat).SetFrac(big.NewInt(minor), pow10(c.Exponent))
}

// RoundHalfEven rounds r to the nearest integer; an exact half goes to the
// even neighbor. Negative values round symmetrically: -2.5 is -2.
func RoundHalfEven(r *big.Rat) *big.Int {
	num := new(big.Int).Abs(r.Num())
	den := r.Denom() // always positive
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))

	twice := new(big.Int).Lsh(rem, 1)
	switch twice.Cmp(den) {
	case 1:
		q.Add(q, big.NewInt(1))
	case 0:
		if q.Bit(0) == 1 {
			q.Add(q, big.NewInt(1))
		}
	}
	if r.Sign() < 0 {
		q.Neg(q)
	}
	return q
}

func pow10(n int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}

// exponents lists active ISO 4217 currencies and their minor-unit digits.
// Funds and precious metals without a minor unit (XAU, XDR, ...) are left
// out on purpose: they cannot be billed in minor units.
var exponents = map[string]int{
	"AED": 2, "AFN": 2, "ALL": 2, "AMD": 2, "ANG": 2, "AOA": 2, "ARS": 2, "AUD": 2, "AWG": 2, "AZN": 2,
	"BAM": 2, "BBD": 2, "BDT": 2, "BGN": 2, "BHD": 3, "BIF": 0, "BMD": 2, "BND": 2, "BOB": 2, "BOV": 2,
	"BRL": 2, "BSD": 2, "BTN": 2, "BWP": 2, "BYN": 2, "BZD": 2,
	"CAD": 2, "CDF": 2, "CHE": 2, "CHF": 2, "CHW": 2, "CLF": 4, "CLP": 0, "CNY": 2, "COP": 2, "COU": 2,
	"CRC": 2, "CUP": 2, "CVE": 2, "CZK": 2,
	"DJF": 0, "DKK": 2, "DOP": 2, "DZD": 2,
	"EGP": 2, "ERN": 2, "ETB": 2, "EUR": 2,
	"FJD": 2, "FKP": 2,
	"GBP": 2, "GEL": 2, "GHS": 2, "GIP": 2, "GMD": 2, "GNF": 0, "GTQ": 2, "GYD": 2,
	"HKD": 2, "HNL": 2, "HTG": 2, "HUF": 2,
	"IDR": 2, "ILS": 2, "INR": 2, "IQD": 3, "IRR": 2, "ISK": 0,
	"JMD": 2, "JOD": 3, "JPY": 0,
	"KES": 2, "KGS": 2, "KHR": 2, "KMF": 0, "KPW": 2, "KRW": 0, "KWD": 3, "KYD": 2, "KZT": 2,
	"LAK": 2, "LBP": 2, "LKR": 2, "LRD": 2, "LSL": 2, "LYD": 3,
	"MAD": 2, "MDL": 2, "MGA": 2, "MKD": 2, "MMK": 2, "MNT": 2, "MOP": 2, "MRU": 2, "MUR": 2, "MVR": 2,
	"MWK": 2, "MXN": 2, "MXV": 2, "MYR": 2, "MZN": 2,
	"NAD": 2, "NGN": 2, "NIO": 2, "NOK": 2, "NPR": 2, "NZD": 2,
	"OMR": 3,
	"PAB": 2, "PEN": 2, "PGK": 2, "PHP": 2, "PKR": 2, "PLN": 2, "PYG": 0,
	"QAR": 2,
	"RON": 2, "RSD": 2, "RUB": 2, "RWF": 0,
	"SAR": 2, "SBD": 2, "SCR": 2, "SDG": 2, "SEK": 2, "SGD": 2, "SHP": 2, "SLE": 2, "SOS": 2, "SRD": 2,
	"SSP": 2, "STN": 2, "SVC": 2, "SYP": 2, "SZL": 2,
	"THB": 2, "TJS": 2, "TMT": 2, "TND": 3, "TOP": 2, "TRY": 2, "TTD": 2, "TWD": 2, "TZS": 2,
	"UAH": 2, "UGX": 0, "USD": 2, "USN": 2, "UYI": 0, "UYU": 2, "UYW": 4, "UZS": 2,
	"VED": 2, "VES": 2, "VND": 0, "VUV": 0,
	"WST": 2,
	"XAF": 0, "XCD": 2, "XCG": 2, "XOF": 0, "XPF": 0,
	"YER": 2,
	"ZAR": 2, "ZMW": 2, "ZWG": 2,
}
