package rating_test

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/money"
	"github.com/untamedbilal/metra/internal/rating"
)

// Rating tests (section 8, MR-1..4, FR-PLN-03..08). Written before the
// rating code, as rule 15.1.3 requires.

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func dp(s string) *decimal.Decimal {
	v := d(s)
	return &v
}

func currency(code string) money.Currency {
	c, ok := money.Lookup(code)
	if !ok {
		panic(code)
	}
	return c
}

var (
	usd     = currency("USD")
	octFrom = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	octTo   = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	october = rating.Period{Start: octFrom, End: octTo}
)

// tokensTiers is the tier table of the worked examples in sections 8.3/8.4.
func tokensTiers() []rating.Tier {
	return []rating.Tier{
		{UpTo: dp("5000000"), UnitPrice: d("0.0020")},
		{UpTo: dp("20000000"), UnitPrice: d("0.0015")},
		{UnitPrice: d("0.0010")},
	}
}

func usageComponent(model rating.Model, tiers []rating.Tier, included string) rating.Component {
	return rating.Component{ID: "c-tokens", Name: "Tokens", MeterKey: "tokens", Model: model, Tiers: tiers, Included: d(included)}
}

// onePart rates a single full-period part.
func onePart(t *testing.T, cur money.Currency, v rating.PlanVersion, usage map[string]decimal.Decimal) rating.Result {
	t.Helper()
	res, err := rating.Rate(rating.Input{
		Currency: cur,
		Period:   october,
		Parts:    []rating.Part{{Start: octFrom, End: octTo, Version: v, Usage: usage}},
	})
	require.NoError(t, err)
	assertTotal(t, res)
	return res
}

func version(cs ...rating.Component) rating.PlanVersion {
	return rating.PlanVersion{ID: "v1", Components: cs}
}

func tokens(n string) map[string]decimal.Decimal { return map[string]decimal.Decimal{"tokens": d(n)} }

// assertTotal checks MR-4: the total is the sum of the rounded lines.
func assertTotal(t *testing.T, res rating.Result) {
	t.Helper()
	var sum int64
	for _, l := range res.Lines {
		sum += l.AmountMinor
	}
	assert.Equal(t, sum, res.TotalMinor, "total must equal the sum of lines (MR-4)")
}

func amounts(res rating.Result) []int64 {
	out := make([]int64, len(res.Lines))
	for i, l := range res.Lines {
		out[i] = l.AmountMinor
	}
	return out
}

// Phase 2 acceptance: worked example 8.3 (graduated).
func TestWorkedExampleGraduated(t *testing.T) {
	res := onePart(t, usd, version(usageComponent(rating.Graduated, tokensTiers(), "1000000")), tokens("9000000"))

	require.Len(t, res.Lines, 1)
	line := res.Lines[0]
	assert.Equal(t, int64(1_450_000), line.AmountMinor, "$14,500.00")
	assert.Equal(t, int64(1_450_000), res.TotalMinor)
	assert.Equal(t, rating.LineUsage, line.Kind)
	assert.True(t, d("9000000").Equal(line.Quantity), "quantity is usage before the allowance")
	assert.Equal(t, "tokens", line.MeterKey)
	assert.Equal(t, "c-tokens", line.ComponentID)
	assert.Equal(t, "Tokens", line.Description)

	steps := map[string]string{}
	for _, s := range line.Steps {
		steps[s.Name] = s.Value
	}
	assert.Equal(t, "9000000", steps["usage"])
	assert.Equal(t, "1000000", steps["included"])
	assert.Equal(t, "8000000", steps["billable"])
	assert.Equal(t, "10000", steps["tier 1"])
	assert.Equal(t, "4500", steps["tier 2"])
	assert.Equal(t, "0", steps["tier 3"])
	assert.Equal(t, "14500", steps["amount"])
	assert.Equal(t, "1450000", steps["rounded"])
}

// Phase 2 acceptance: worked example 8.4 (volume).
func TestWorkedExampleVolume(t *testing.T) {
	res := onePart(t, usd, version(usageComponent(rating.Volume, tokensTiers(), "1000000")), tokens("9000000"))
	require.Len(t, res.Lines, 1)
	assert.Equal(t, int64(1_200_000), res.Lines[0].AmountMinor, "$12,000.00")
}

// Section 8.1: tiers cover (previous up_to, up_to].
func TestTierBoundaries(t *testing.T) {
	tiers := []rating.Tier{
		{UpTo: dp("100"), UnitPrice: d("1")},
		{UpTo: dp("200"), UnitPrice: d("0.5")},
		{UnitPrice: d("0.1")},
	}
	for _, c := range []struct {
		model rating.Model
		usage string
		want  int64 // cents
	}{
		{rating.Graduated, "0", 0},
		{rating.Graduated, "100", 10000},
		{rating.Graduated, "150", 12500},
		{rating.Graduated, "200", 15000},
		{rating.Graduated, "250", 15500},
		{rating.Volume, "0", 0},
		{rating.Volume, "100", 10000},    // exactly up_to: lower tier
		{rating.Volume, "100.5", 5025},   // just above: next tier for all units
		{rating.Volume, "200", 10000},    // 200 x 0.5
		{rating.Volume, "1000", 10000},   // open tier: 1000 x 0.1
		{rating.Graduated, "-50", 0},     // billable is never negative (8.2)
		{rating.Volume, "0.000001", 0},   // a millionth of a cent rounds to 0
		{rating.Graduated, "100.004", 10000},
		{rating.Graduated, "100.01", 10000}, // 10000.5 cents: half to even
		{rating.Graduated, "100.03", 10002}, // 10001.5 cents: half to even
	} {
		t.Run(fmt.Sprintf("%s/%s", c.model, c.usage), func(t *testing.T) {
			res := onePart(t, usd, version(usageComponent(c.model, tiers, "0")), tokens(c.usage))
			assert.Equal(t, c.want, res.Lines[0].AmountMinor)
		})
	}
}

// Section 8.2: the allowance comes off before tiers.
func TestAllowance(t *testing.T) {
	tiers := []rating.Tier{{UpTo: dp("100"), UnitPrice: d("1")}, {UnitPrice: d("0.5")}}
	for usage, want := range map[string]int64{"0": 0, "50": 0, "100": 0, "150": 5000, "250": 12500} {
		res := onePart(t, usd, version(usageComponent(rating.Graduated, tiers, "100")), tokens(usage))
		assert.Equal(t, want, res.Lines[0].AmountMinor, "usage %s", usage)
	}
}

func TestPerUnitAndFlat(t *testing.T) {
	perUnit := rating.Component{ID: "c1", Name: "Calls", MeterKey: "calls", Model: rating.PerUnit, UnitPrice: d("0.0004"), Included: d("1000000")}
	flat := rating.Component{ID: "c2", Name: "Platform fee", Model: rating.Flat, Amount: d("49.00")}
	res := onePart(t, usd, version(perUnit, flat), map[string]decimal.Decimal{"calls": d("9000000")})

	require.Len(t, res.Lines, 2)
	assert.Equal(t, []int64{320000, 4900}, amounts(res))
	assert.Equal(t, rating.LineFlat, res.Lines[1].Kind)
	assert.True(t, d("1").Equal(res.Lines[1].Quantity))
	assert.Empty(t, res.Lines[1].MeterKey)
	assert.Equal(t, int64(324900), res.TotalMinor)
}

// MR-3: half to even, and only once per line.
func TestRoundingOncePerLineHalfToEven(t *testing.T) {
	perUnit := func(price string) rating.PlanVersion {
		return version(rating.Component{ID: "c", Name: "x", MeterKey: "m", Model: rating.PerUnit, UnitPrice: d(price)})
	}
	one := map[string]decimal.Decimal{"m": d("1")}
	assert.Equal(t, []int64{12}, amounts(onePart(t, usd, perUnit("0.125"), one)), "0.125 -> 0.12")
	assert.Equal(t, []int64{14}, amounts(onePart(t, usd, perUnit("0.135"), one)), "0.135 -> 0.14")
	assert.Equal(t, []int64{13}, amounts(onePart(t, usd, perUnit("0.1250001"), one)))

	// Two tiers of half a cent each: rounding each tier would give 0 + 0,
	// rounding the line once gives 1 cent.
	tiers := []rating.Tier{{UpTo: dp("1"), UnitPrice: d("0.005")}, {UnitPrice: d("0.005")}}
	res := onePart(t, usd, version(usageComponent(rating.Graduated, tiers, "0")), tokens("2"))
	assert.Equal(t, []int64{1}, amounts(res))
}

func TestCurrencyExponents(t *testing.T) {
	flat := func(amount string) rating.PlanVersion {
		return version(rating.Component{ID: "c", Name: "fee", Model: rating.Flat, Amount: d(amount)})
	}
	assert.Equal(t, []int64{100}, amounts(onePart(t, currency("JPY"), flat("100.5"), nil)))
	assert.Equal(t, []int64{102}, amounts(onePart(t, currency("JPY"), flat("101.5"), nil)))
	assert.Equal(t, []int64{1234}, amounts(onePart(t, currency("BHD"), flat("1.2345"), nil)))
	assert.Equal(t, []int64{12345}, amounts(onePart(t, currency("CLF"), flat("1.2345"), nil)))
}

// FR-PLN-05, section 8.5: only usage lines count toward the commit.
func TestMinimumCommit(t *testing.T) {
	perUnit := rating.Component{ID: "c1", Name: "Calls", MeterKey: "calls", Model: rating.PerUnit, UnitPrice: d("1")}
	flat := rating.Component{ID: "c2", Name: "Platform fee", Model: rating.Flat, Amount: d("49")}
	v := version(perUnit, flat)
	v.MinimumCommit = dp("100")

	calls := func(n string) map[string]decimal.Decimal { return map[string]decimal.Decimal{"calls": d(n)} }

	res := onePart(t, usd, v, calls("30"))
	require.Len(t, res.Lines, 3)
	assert.Equal(t, []int64{3000, 4900, 7000}, amounts(res), "flat fee does not count toward the commit")
	assert.Equal(t, rating.LineMinimum, res.Lines[2].Kind)
	assert.Empty(t, res.Lines[2].ComponentID)
	assert.Equal(t, int64(14900), res.TotalMinor)

	assert.Equal(t, []int64{10000, 4900}, amounts(onePart(t, usd, v, calls("100"))), "exactly at commit: no top-up")
	assert.Equal(t, []int64{15000, 4900}, amounts(onePart(t, usd, v, calls("150"))), "above commit: no top-up")
	assert.Equal(t, []int64{0, 4900, 10000}, amounts(onePart(t, usd, v, nil)), "no usage: full commit")
}

// FR-PLN-07, FR-PLN-08: a mid-period plan change splits the period. Flat
// fees, allowances, and commits are prorated by seconds; tier thresholds
// are not.
func TestSplitPeriod(t *testing.T) {
	change := time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC) // 10 of 31 days

	a := rating.PlanVersion{ID: "plan-a", Components: []rating.Component{
		{ID: "a-fee", Name: "Fee A", Model: rating.Flat, Amount: d("31")},
		{ID: "a-tok", Name: "Tokens A", MeterKey: "tokens", Model: rating.PerUnit, UnitPrice: d("0.01"), Included: d("3100")},
	}}
	b := rating.PlanVersion{ID: "plan-b", MinimumCommit: dp("31"), Components: []rating.Component{
		{ID: "b-fee", Name: "Fee B", Model: rating.Flat, Amount: d("62")},
		{ID: "b-tok", Name: "Tokens B", MeterKey: "tokens", Model: rating.Graduated, Tiers: []rating.Tier{
			{UpTo: dp("100"), UnitPrice: d("0.01")}, {UnitPrice: d("0.001")},
		}},
	}}

	res, err := rating.Rate(rating.Input{Currency: usd, Period: october, Parts: []rating.Part{
		// Given out of order on purpose: lines come out by part start.
		{Start: change, End: octTo, Version: b, Usage: tokens("1100")},
		{Start: octFrom, End: change, Version: a, Usage: tokens("1500")},
	}})
	require.NoError(t, err)
	assertTotal(t, res)

	type row struct {
		kind    rating.LineKind
		version string
		amount  int64
	}
	var got []row
	for _, l := range res.Lines {
		got = append(got, row{l.Kind, l.PlanVersionID, l.AmountMinor})
	}
	assert.Equal(t, []row{
		{rating.LineFlat, "plan-a", 1000},  // 31 x 10/31
		{rating.LineUsage, "plan-a", 500},  // allowance 3100 x 10/31 = 1000; (1500 - 1000) x 0.01
		{rating.LineFlat, "plan-b", 4200},  // 62 x 21/31
		{rating.LineUsage, "plan-b", 200},  // tiers not prorated: 100 x 0.01 + 1000 x 0.001
		{rating.LineMinimum, "plan-b", 1900}, // commit 31 x 21/31 = 21.00, minus 2.00 of usage
	}, got)
	assert.Equal(t, octFrom, res.Lines[0].PartStart)
	assert.Equal(t, change, res.Lines[0].PartEnd)
	assert.Equal(t, change, res.Lines[4].PartStart)
}

// The allowance is prorated exactly, not rounded (FR-PLN-08).
func TestProratedAllowanceStaysExact(t *testing.T) {
	third := octFrom.Add(octTo.Sub(octFrom) / 3)
	v := version(rating.Component{ID: "c", Name: "Calls", MeterKey: "calls", Model: rating.PerUnit, UnitPrice: d("3"), Included: d("1")})
	res, err := rating.Rate(rating.Input{Currency: usd, Period: october, Parts: []rating.Part{
		{Start: octFrom, End: third, Version: v, Usage: map[string]decimal.Decimal{"calls": d("1")}},
	}})
	require.NoError(t, err)
	// Allowance 1/3, billable 2/3, amount exactly 2.00: no rounding drift.
	assert.Equal(t, []int64{200}, amounts(res))
	for _, s := range res.Lines[0].Steps {
		if s.Name == "included" {
			assert.Equal(t, "1/3", s.Value)
		}
	}
}

func TestUsageForUnknownMetersIsIgnored(t *testing.T) {
	res := onePart(t, usd, version(usageComponent(rating.PerUnit, nil, "0")), map[string]decimal.Decimal{"other": d("5")})
	assert.Equal(t, []int64{0}, amounts(res))
}

// INV-6: the same input always gives the same output, whatever the map
// iteration order.
func TestDeterministic(t *testing.T) {
	var cs []rating.Component
	usage := map[string]decimal.Decimal{}
	for i := range 20 {
		key := fmt.Sprintf("m%02d", i)
		cs = append(cs, rating.Component{ID: key, Name: key, MeterKey: key, Model: rating.PerUnit, UnitPrice: d("0.0101")})
		usage[key] = decimal.NewFromInt(int64(i*137 + 1))
	}
	in := rating.Input{Currency: usd, Period: october, Parts: []rating.Part{{Start: octFrom, End: octTo, Version: version(cs...), Usage: usage}}}
	first, err := rating.Rate(in)
	require.NoError(t, err)
	for range 50 {
		again, err := rating.Rate(in)
		require.NoError(t, err)
		require.True(t, reflect.DeepEqual(first, again))
	}
}

func TestOverflow(t *testing.T) {
	v := version(rating.Component{ID: "c", Name: "x", MeterKey: "m", Model: rating.PerUnit, UnitPrice: d("1000000000")})
	_, err := rating.Rate(rating.Input{Currency: usd, Period: october, Parts: []rating.Part{
		{Start: octFrom, End: octTo, Version: v, Usage: map[string]decimal.Decimal{"m": d("1000000000000")}},
	}})
	require.ErrorIs(t, err, money.ErrOverflow)

	// Each line fits (5e18 minor units), but their total does not.
	big := rating.Component{ID: "a", Name: "a", MeterKey: "m", Model: rating.PerUnit, UnitPrice: d("500000000000000")}
	big2 := big
	big2.ID = "b"
	_, err = rating.Rate(rating.Input{Currency: usd, Period: october, Parts: []rating.Part{
		{Start: octFrom, End: octTo, Version: version(big, big2), Usage: map[string]decimal.Decimal{"m": d("100")}},
	}})
	require.ErrorIs(t, err, money.ErrOverflow)
}

func TestNoPartsRatesToZero(t *testing.T) {
	res, err := rating.Rate(rating.Input{Currency: usd, Period: october})
	require.NoError(t, err)
	assert.Empty(t, res.Lines)
	assert.Zero(t, res.TotalMinor)
}

func TestRejectsBadInput(t *testing.T) {
	v := version(rating.Component{ID: "c", Name: "fee", Model: rating.Flat, Amount: d("1")})
	mid := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
	for name, in := range map[string]rating.Input{
		"empty period":    {Currency: usd, Period: rating.Period{Start: octTo, End: octFrom}},
		"no currency":     {Period: october, Parts: []rating.Part{{Start: octFrom, End: octTo, Version: v}}},
		"empty part":      {Currency: usd, Period: october, Parts: []rating.Part{{Start: mid, End: mid, Version: v}}},
		"before period":   {Currency: usd, Period: october, Parts: []rating.Part{{Start: octFrom.Add(-time.Second), End: mid, Version: v}}},
		"after period":    {Currency: usd, Period: october, Parts: []rating.Part{{Start: mid, End: octTo.Add(time.Second), Version: v}}},
		"overlap":         {Currency: usd, Period: october, Parts: []rating.Part{{Start: octFrom, End: mid.Add(time.Second), Version: v}, {Start: mid, End: octTo, Version: v}}},
		"invalid version": {Currency: usd, Period: october, Parts: []rating.Part{{Start: octFrom, End: octTo, Version: rating.PlanVersion{ID: "v"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := rating.Rate(in)
			require.Error(t, err)
		})
	}
}
