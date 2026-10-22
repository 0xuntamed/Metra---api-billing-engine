package rating

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"time"

	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/money"
)

// Rate rates every part of the period and returns the lines in order:
// parts by start time, each part's components in plan order, then the
// part's minimum commit top-up. The total is the sum of the rounded lines
// and is never rounded again (MR-4).
func Rate(in Input) (Result, error) {
	if c, ok := money.Lookup(in.Currency.Code); !ok || c != in.Currency {
		return Result{}, fmt.Errorf("rating: unknown currency %q", in.Currency.Code)
	}
	if !in.Period.Start.Before(in.Period.End) {
		return Result{}, errors.New("rating: period start must be before its end")
	}

	parts := slices.Clone(in.Parts)
	slices.SortStableFunc(parts, func(a, b Part) int { return a.Start.Compare(b.Start) })
	for i, p := range parts {
		switch {
		case !p.Start.Before(p.End):
			return Result{}, fmt.Errorf("rating: part %d: start must be before end", i)
		case p.Start.Before(in.Period.Start) || p.End.After(in.Period.End):
			return Result{}, fmt.Errorf("rating: part %d lies outside the period", i)
		case i > 0 && p.Start.Before(parts[i-1].End):
			return Result{}, fmt.Errorf("rating: parts %d and %d overlap", i-1, i)
		}
		if err := p.Version.Validate(); err != nil {
			return Result{}, fmt.Errorf("rating: plan version %s: %w", p.Version.ID, err)
		}
	}

	var res Result
	for _, p := range parts {
		lines, err := ratePart(in.Currency, in.Period, p)
		if err != nil {
			return Result{}, err
		}
		for _, l := range lines {
			if res.TotalMinor, err = addMinor(res.TotalMinor, l.AmountMinor); err != nil {
				return Result{}, fmt.Errorf("rating: total: %w", err)
			}
		}
		res.Lines = append(res.Lines, lines...)
	}
	return res, nil
}

// ratePart rates one part: a line per component, then the commit top-up.
func ratePart(cur money.Currency, period Period, p Part) ([]Line, error) {
	frac := proration(period, p.Start, p.End)
	var (
		lines    []Line
		usageSum int64
	)
	for _, c := range p.Version.Components {
		line := Line{
			PartStart:     p.Start,
			PartEnd:       p.End,
			PlanVersionID: p.Version.ID,
			ComponentID:   c.ID,
			Description:   c.Name,
		}
		var amount *big.Rat
		if c.Model == Flat {
			line.Kind, line.Quantity = LineFlat, decimal.NewFromInt(1)
			amount, line.Steps = rateFlat(c, frac)
		} else {
			usage := p.Usage[c.MeterKey]
			line.Kind, line.MeterKey, line.Quantity = LineUsage, c.MeterKey, usage
			amount, line.Steps = rateUsage(c, usage, frac)
		}

		minor, err := cur.ToMinor(amount)
		if err != nil {
			return nil, fmt.Errorf("rating: %s: %w", c.Name, err)
		}
		line.AmountMinor = minor
		line.Steps = append(line.Steps,
			Step{Name: "amount", Detail: "exact amount in " + cur.Code, Value: ratString(amount)},
			Step{Name: "rounded", Detail: "minor units, rounded half to even once per line (MR-3)", Value: fmt.Sprint(minor)})
		if line.Kind == LineUsage {
			if usageSum, err = addMinor(usageSum, minor); err != nil {
				return nil, fmt.Errorf("rating: usage total: %w", err)
			}
		}
		lines = append(lines, line)
	}

	if p.Version.MinimumCommit != nil {
		top, err := minimumTopUp(cur, *p.Version.MinimumCommit, frac, usageSum)
		if err != nil {
			return nil, err
		}
		if top != nil {
			top.PartStart, top.PartEnd, top.PlanVersionID = p.Start, p.End, p.Version.ID
			lines = append(lines, *top)
		}
	}
	return lines, nil
}

// proration is the share of the period that [start, end) covers, exact
// (section 8.6). Durations are compared in nanoseconds; with whole-second
// boundaries this is the ratio of seconds.
func proration(period Period, start, end time.Time) *big.Rat {
	return big.NewRat(int64(end.Sub(start)), int64(period.End.Sub(period.Start)))
}

func rateFlat(c Component, frac *big.Rat) (*big.Rat, []Step) {
	fee := c.Amount.Rat()
	steps := []Step{{Name: "fee", Detail: "flat fee for a full period", Value: ratString(fee)}}
	if frac.Cmp(big.NewRat(1, 1)) != 0 {
		steps = append(steps, Step{Name: "proration", Detail: "share of the period covered", Value: ratString(frac)})
	}
	return new(big.Rat).Mul(fee, frac), steps
}

// rateUsage applies the allowance (prorated, exact) and then the model's
// prices (sections 8.1, 8.2).
func rateUsage(c Component, usage decimal.Decimal, frac *big.Rat) (*big.Rat, []Step) {
	included := new(big.Rat).Mul(c.Included.Rat(), frac)
	billable := new(big.Rat).Sub(usage.Rat(), included)
	if billable.Sign() < 0 {
		billable.SetInt64(0)
	}
	steps := []Step{
		{Name: "usage", Detail: "metered quantity", Value: usage.String()},
		{Name: "included", Detail: "free allowance for this part", Value: ratString(included)},
		{Name: "billable", Detail: "max(0, usage - included)", Value: ratString(billable)},
	}

	switch c.Model {
	case PerUnit:
		amount := new(big.Rat).Mul(billable, c.UnitPrice.Rat())
		return amount, append(steps, Step{
			Name: "unit price", Detail: fmt.Sprintf("%s x %s", ratString(billable), c.UnitPrice), Value: ratString(amount),
		})
	case Volume:
		i, t := volumeTier(c.Tiers, billable)
		amount := new(big.Rat).Mul(billable, t.UnitPrice.Rat())
		return amount, append(steps, Step{
			Name:   fmt.Sprintf("tier %d", i+1),
			Detail: fmt.Sprintf("all %s units x %s", ratString(billable), t.UnitPrice),
			Value:  ratString(amount),
		})
	default: // Graduated
		amount := new(big.Rat)
		lower := new(big.Rat)
		for i, t := range c.Tiers {
			units := new(big.Rat).Sub(billable, lower)
			if t.UpTo != nil {
				upper := t.UpTo.Rat()
				if billable.Cmp(upper) > 0 {
					units.Sub(upper, lower)
				}
				lower = upper
			}
			if units.Sign() < 0 {
				units.SetInt64(0)
			}
			tierAmount := new(big.Rat).Mul(units, t.UnitPrice.Rat())
			amount.Add(amount, tierAmount)
			steps = append(steps, Step{
				Name:   fmt.Sprintf("tier %d", i+1),
				Detail: fmt.Sprintf("%s units x %s", ratString(units), t.UnitPrice),
				Value:  ratString(tierAmount),
			})
		}
		return amount, steps
	}
}

// volumeTier finds the tier that holds the billable total: the first one
// whose up_to is at or above it (section 8.1).
func volumeTier(tiers []Tier, billable *big.Rat) (int, Tier) {
	for i, t := range tiers {
		if t.UpTo == nil || billable.Cmp(t.UpTo.Rat()) <= 0 {
			return i, t
		}
	}
	return len(tiers) - 1, tiers[len(tiers)-1] // unreachable: Validate keeps the last tier open
}

// minimumTopUp returns the commit top-up line for a part, or nil when the
// part's usage lines reach the prorated commit (section 8.5). The prorated
// commit is rounded once, so the top-up is an exact integer.
func minimumTopUp(cur money.Currency, commit decimal.Decimal, frac *big.Rat, usageSum int64) (*Line, error) {
	prorated := new(big.Rat).Mul(commit.Rat(), frac)
	commitMinor, err := cur.ToMinor(prorated)
	if err != nil {
		return nil, fmt.Errorf("rating: minimum commit: %w", err)
	}
	if usageSum >= commitMinor {
		return nil, nil
	}
	top := commitMinor - usageSum
	return &Line{
		Kind:        LineMinimum,
		Description: "Minimum commit top-up",
		Quantity:    decimal.NewFromInt(1),
		AmountMinor: top,
		Steps: []Step{
			{Name: "commit", Detail: "minimum commit for a full period", Value: commit.String()},
			{Name: "proration", Detail: "share of the period covered", Value: ratString(frac)},
			{Name: "commit rounded", Detail: "prorated commit in minor units", Value: fmt.Sprint(commitMinor)},
			{Name: "usage lines", Detail: "sum of this part's rounded usage lines", Value: fmt.Sprint(usageSum)},
			{Name: "rounded", Detail: "top-up in minor units", Value: fmt.Sprint(top)},
		},
	}, nil
}

func addMinor(a, b int64) (int64, error) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, money.ErrOverflow
	}
	return a + b, nil
}

// ratString writes r exactly: as a decimal when it terminates, else as a
// fraction such as "1/3".
func ratString(r *big.Rat) string {
	if r.IsInt() {
		return r.Num().String()
	}
	den := new(big.Int).Set(r.Denom())
	digits := 0
	for _, p := range []int64{2, 5} {
		n, rem := 0, new(big.Int)
		for {
			q, m := new(big.Int).QuoRem(den, big.NewInt(p), rem)
			if m.Sign() != 0 {
				break
			}
			den, n = q, n+1
		}
		digits = max(digits, n)
	}
	if den.Cmp(big.NewInt(1)) != 0 {
		return r.String()
	}
	return r.FloatString(digits)
}
