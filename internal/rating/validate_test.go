package rating_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/rating"
)

func TestValidateAcceptsEveryModel(t *testing.T) {
	v := rating.PlanVersion{ID: "v", MinimumCommit: dp("100"), Components: []rating.Component{
		{ID: "a", Name: "Fee", Model: rating.Flat, Amount: d("49")},
		{ID: "b", Name: "Calls", MeterKey: "calls", Model: rating.PerUnit, UnitPrice: d("0.0004"), Included: d("1000")},
		usageComponent(rating.Graduated, tokensTiers(), "1000000"),
		{ID: "d", Name: "Seats", MeterKey: "seats", Model: rating.Volume, Tiers: tokensTiers()},
	}}
	require.NoError(t, v.Validate())
}

func TestValidateRejects(t *testing.T) {
	ok := func() rating.Component { return usageComponent(rating.Graduated, tokensTiers(), "0") }
	manyTiers := make([]rating.Tier, 101)
	for i := range manyTiers[:100] {
		u := decimal.NewFromInt(int64(i + 1))
		manyTiers[i] = rating.Tier{UpTo: &u, UnitPrice: d("1")}
	}

	cases := map[string]func(c *rating.Component){
		"empty name":             func(c *rating.Component) { c.Name = "" },
		"control char name":      func(c *rating.Component) { c.Name = "a\tb" },
		"long name":              func(c *rating.Component) { c.Name = strings.Repeat("n", 101) },
		"unknown model":          func(c *rating.Component) { c.Model = "tiered" },
		"no meter":               func(c *rating.Component) { c.MeterKey = "" },
		"negative included":      func(c *rating.Component) { c.Included = d("-1") },
		"no tiers":               func(c *rating.Component) { c.Tiers = nil },
		"last tier closed":       func(c *rating.Component) { c.Tiers[2].UpTo = dp("30000000") },
		"middle tier open":       func(c *rating.Component) { c.Tiers[1].UpTo = nil },
		"up_to not increasing":   func(c *rating.Component) { c.Tiers[1].UpTo = dp("5000000") },
		"up_to zero":             func(c *rating.Component) { c.Tiers[0].UpTo = dp("0") },
		"negative tier price":    func(c *rating.Component) { c.Tiers[0].UnitPrice = d("-0.1") },
		"too precise price":      func(c *rating.Component) { c.Tiers[0].UnitPrice = d("0.0000000000001") },
		"too many tiers":         func(c *rating.Component) { c.Tiers = manyTiers },
		"tiers with unit price":  func(c *rating.Component) { c.UnitPrice = d("1") },
		"tiered with amount":     func(c *rating.Component) { c.Amount = d("1") },
		"per_unit with tiers":    func(c *rating.Component) { c.Model = rating.PerUnit },
		"negative unit price":    func(c *rating.Component) { c.Model, c.Tiers, c.UnitPrice = rating.PerUnit, nil, d("-1") },
		"flat with meter":        func(c *rating.Component) { c.Model, c.Tiers, c.Amount = rating.Flat, nil, d("1") },
		"flat with included":     func(c *rating.Component) { *c = rating.Component{ID: "f", Name: "f", Model: rating.Flat, Included: d("1")} },
		"flat negative":          func(c *rating.Component) { *c = rating.Component{ID: "f", Name: "f", Model: rating.Flat, Amount: d("-1")} },
		"flat with tiers":        func(c *rating.Component) { c.Model, c.MeterKey = rating.Flat, "" },
		"flat with unit price":   func(c *rating.Component) { *c = rating.Component{ID: "f", Name: "f", Model: rating.Flat, UnitPrice: d("1")} },
		"huge price":             func(c *rating.Component) { c.Tiers[0].UnitPrice = d("1000000000000000") },
		"too precise included":   func(c *rating.Component) { c.Included = d("0.0000000000001") },
		"long meter key":         func(c *rating.Component) { c.MeterKey = strings.Repeat("m", 65) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := ok()
			c.Tiers = append([]rating.Tier(nil), c.Tiers...)
			mutate(&c)
			err := rating.PlanVersion{ID: "v", Components: []rating.Component{c}}.Validate()
			var vErr *validate.Error
			require.ErrorAs(t, err, &vErr)
			assert.Contains(t, vErr.Field, "components[0]")
		})
	}
}

func TestValidateVersionRules(t *testing.T) {
	fee := rating.Component{ID: "a", Name: "Fee", Model: rating.Flat, Amount: d("1")}
	var vErr *validate.Error

	require.ErrorAs(t, rating.PlanVersion{ID: "v"}.Validate(), &vErr, "needs a component (FR-PLN-02)")

	require.ErrorAs(t, rating.PlanVersion{ID: "v", Components: []rating.Component{fee, fee}}.Validate(), &vErr, "duplicate IDs")

	neg := d("-1")
	require.ErrorAs(t, rating.PlanVersion{ID: "v", MinimumCommit: &neg, Components: []rating.Component{fee}}.Validate(), &vErr)
	assert.Equal(t, "minimum_commit", vErr.Field)

	var many []rating.Component
	for i := range 51 {
		c := fee
		c.ID = fmt.Sprintf("c%d", i)
		many = append(many, c)
	}
	require.ErrorAs(t, rating.PlanVersion{ID: "v", Components: many}.Validate(), &vErr)
}
