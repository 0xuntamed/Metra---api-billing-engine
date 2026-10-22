package rating_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"pgregory.net/rapid"

	"github.com/untamedbilal/metra/internal/rating"
)

// Phase 2 acceptance: property tests (section 14).

// genDecimal draws a non-negative decimal with up to `places` fraction digits.
func genDecimal(t *rapid.T, label string, maxUnits int64, places int32) decimal.Decimal {
	return decimal.New(rapid.Int64Range(0, maxUnits).Draw(t, label), -rapid.Int32Range(0, places).Draw(t, label+".exp"))
}

// genTiers draws 1 to 5 tiers with strictly increasing up_to and an open
// last tier.
func genTiers(t *rapid.T) []rating.Tier {
	n := rapid.IntRange(1, 5).Draw(t, "tiers")
	tiers := make([]rating.Tier, n)
	upTo := decimal.Zero
	for i := range tiers {
		tiers[i].UnitPrice = genDecimal(t, "price", 100000, 6)
		if i < n-1 {
			upTo = upTo.Add(genDecimal(t, "width", 1_000_000, 2)).Add(decimal.New(1, -2))
			u := upTo
			tiers[i].UpTo = &u
		}
	}
	return tiers
}

func rateOne(t *rapid.T, v rating.PlanVersion, usage map[string]decimal.Decimal) rating.Result {
	res, err := rating.Rate(rating.Input{
		Currency: usd,
		Period:   october,
		Parts:    []rating.Part{{Start: octFrom, End: octTo, Version: v, Usage: usage}},
	})
	if err != nil {
		t.Fatalf("rate: %v", err)
	}
	return res
}

// The graduated total never decreases when usage increases.
func TestGraduatedIsMonotonic(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		c := rating.Component{
			ID: "c", Name: "tokens", MeterKey: "tokens", Model: rating.Graduated,
			Tiers: genTiers(t), Included: genDecimal(t, "included", 1_000_000, 2),
		}
		a := genDecimal(t, "a", 50_000_000, 3)
		b := a.Add(genDecimal(t, "delta", 5_000_000, 3))

		ra := rateOne(t, version(c), map[string]decimal.Decimal{"tokens": a})
		rb := rateOne(t, version(c), map[string]decimal.Decimal{"tokens": b})
		if ra.TotalMinor > rb.TotalMinor {
			t.Fatalf("usage %s costs %d but more usage %s costs %d", a, ra.TotalMinor, b, rb.TotalMinor)
		}
	})
}

// Usage 0 gives 0, or only flat and minimum lines.
func TestZeroUsageCostsOnlyFlatAndMinimum(t *testing.T) {
	models := []rating.Model{rating.Flat, rating.PerUnit, rating.Graduated, rating.Volume}
	rapid.Check(t, func(t *rapid.T) {
		var cs []rating.Component
		for i := range rapid.IntRange(1, 6).Draw(t, "components") {
			c := rating.Component{ID: fmt.Sprintf("c%d", i), Name: "c", Model: rapid.SampledFrom(models).Draw(t, "model")}
			switch c.Model {
			case rating.Flat:
				c.Amount = genDecimal(t, "amount", 1_000_000, 2)
			case rating.PerUnit:
				c.MeterKey, c.UnitPrice = "m", genDecimal(t, "price", 100000, 6)
			default:
				c.MeterKey, c.Tiers = "m", genTiers(t)
			}
			if c.Model != rating.Flat {
				c.Included = genDecimal(t, "included", 1000, 0)
			}
			cs = append(cs, c)
		}
		v := version(cs...)
		if rapid.Bool().Draw(t, "commit") {
			commit := genDecimal(t, "commit", 1_000_000, 2)
			v.MinimumCommit = &commit
		}

		res := rateOne(t, v, map[string]decimal.Decimal{"m": decimal.Zero})
		var sum int64
		for _, l := range res.Lines {
			if l.Kind == rating.LineUsage && l.AmountMinor != 0 {
				t.Fatalf("usage line %s costs %d at zero usage", l.ComponentID, l.AmountMinor)
			}
			sum += l.AmountMinor
		}
		if sum != res.TotalMinor {
			t.Fatalf("total %d != sum of lines %d", res.TotalMinor, sum)
		}
	})
}

// Splitting a period at any second and adding the prorated flat fees gives
// the full fee within 1 minor unit.
func TestSplitFlatFeeSumsToFullFee(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		fee := rating.Component{ID: "fee", Name: "fee", Model: rating.Flat, Amount: genDecimal(t, "fee", 100_000_000, 4)}
		v := version(fee)
		seconds := int64(octTo.Sub(octFrom) / time.Second)
		split := octFrom.Add(time.Duration(rapid.Int64Range(1, seconds-1).Draw(t, "split")) * time.Second)

		full := rateOne(t, v, nil).TotalMinor
		parts, err := rating.Rate(rating.Input{Currency: usd, Period: october, Parts: []rating.Part{
			{Start: octFrom, End: split, Version: v},
			{Start: split, End: octTo, Version: v},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if diff := parts.TotalMinor - full; diff < -1 || diff > 1 {
			t.Fatalf("fee %s split at %s: parts %d, full %d", fee.Amount, split, parts.TotalMinor, full)
		}
	})
}
