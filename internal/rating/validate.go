package rating

import (
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/platform/validate"
)

// Limits on what a plan version may hold.
const (
	maxComponents = 50
	maxTiers      = 100
	// maxPlaces is the most fraction digits of a price or quantity
	// (0.000000000001 is the smallest step).
	maxPlaces = 12
)

// maxMagnitude bounds every price and quantity in a plan.
var maxMagnitude = decimal.New(1, 15)

// Validate checks a plan version: 1 to 50 valid components with distinct
// IDs (FR-PLN-02) and a non-negative minimum commit (FR-PLN-05). Errors are
// *validate.Error with a field path such as "components[1].tiers[0].up_to".
func (v PlanVersion) Validate() error {
	if len(v.Components) == 0 {
		return validate.Errorf("components", "a plan version needs at least one price component")
	}
	if len(v.Components) > maxComponents {
		return validate.Errorf("components", "at most %d price components", maxComponents)
	}
	seen := make(map[string]bool, len(v.Components))
	for i, c := range v.Components {
		prefix := fmt.Sprintf("components[%d]", i)
		if seen[c.ID] {
			return validate.Errorf(prefix+".id", "duplicate component ID %q", c.ID)
		}
		seen[c.ID] = true
		if err := c.validate(prefix); err != nil {
			return err
		}
	}
	if v.MinimumCommit != nil {
		return checkAmount("minimum_commit", *v.MinimumCommit)
	}
	return nil
}

func (c Component) validate(prefix string) error {
	field := func(name string) string { return prefix + "." + name }
	if err := validate.Text(field("name"), c.Name, 100); err != nil {
		return err
	}

	switch c.Model {
	case Flat:
		if c.MeterKey != "" || len(c.Tiers) > 0 || !c.UnitPrice.IsZero() || !c.Included.IsZero() {
			return validate.Errorf(prefix, "a flat component takes only an amount")
		}
		return checkAmount(field("amount"), c.Amount)

	case PerUnit:
		if len(c.Tiers) > 0 || !c.Amount.IsZero() {
			return validate.Errorf(prefix, "a per_unit component takes a unit price and an allowance only")
		}
		if err := validate.Text(field("meter"), c.MeterKey, 64); err != nil {
			return err
		}
		if err := checkAmount(field("unit_price"), c.UnitPrice); err != nil {
			return err
		}
		return checkAmount(field("included"), c.Included)

	case Graduated, Volume:
		if !c.UnitPrice.IsZero() || !c.Amount.IsZero() {
			return validate.Errorf(prefix, "a %s component takes tiers and an allowance only", c.Model)
		}
		if err := validate.Text(field("meter"), c.MeterKey, 64); err != nil {
			return err
		}
		if err := checkTiers(field("tiers"), c.Tiers); err != nil {
			return err
		}
		return checkAmount(field("included"), c.Included)

	default:
		return validate.Errorf(field("model"), "must be one of flat, per_unit, graduated, volume")
	}
}

// checkTiers enforces section 8.1: strictly increasing up_to values above 0
// and an open last tier.
func checkTiers(field string, tiers []Tier) error {
	if len(tiers) == 0 || len(tiers) > maxTiers {
		return validate.Errorf(field, "need 1 to %d tiers", maxTiers)
	}
	prev := decimal.Zero
	for i, t := range tiers {
		f := fmt.Sprintf("%s[%d]", field, i)
		if err := checkAmount(f+".unit_price", t.UnitPrice); err != nil {
			return err
		}
		last := i == len(tiers)-1
		switch {
		case last && t.UpTo != nil:
			return validate.Errorf(f+".up_to", "the last tier must be open (no up_to)")
		case last:
			continue
		case t.UpTo == nil:
			return validate.Errorf(f+".up_to", "only the last tier may be open")
		}
		if err := checkAmount(f+".up_to", *t.UpTo); err != nil {
			return err
		}
		if !t.UpTo.GreaterThan(prev) {
			return validate.Errorf(f+".up_to", "must be greater than %s", prev)
		}
		prev = *t.UpTo
	}
	return nil
}

// checkAmount accepts a non-negative value below 10^15 with at most 12
// fraction digits.
func checkAmount(field string, x decimal.Decimal) error {
	switch {
	case x.IsNegative():
		return validate.Errorf(field, "must not be negative")
	case !x.Equal(x.Truncate(maxPlaces)):
		return validate.Errorf(field, "at most %d decimal places", maxPlaces)
	case x.GreaterThanOrEqual(maxMagnitude):
		return validate.Errorf(field, "must be below %s", maxMagnitude)
	}
	return nil
}
