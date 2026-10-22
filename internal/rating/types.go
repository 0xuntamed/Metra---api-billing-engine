// Package rating turns usage into money (section 8). It is a pure library:
// no I/O, no database, no clock. Every input, the time included, is passed
// in as data, so the same input always gives the same output (INV-6), and
// invoices and the simulator share this one implementation (FR-SIM-04).
//
// Arithmetic is exact (math/big.Rat) until the single rounding of each line
// to minor units, half to even (MR-3, ADR-0006).
package rating

import (
	"time"

	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/money"
)

// Model is a pricing model (FR-PLN-03).
type Model string

const (
	// Flat is a fixed fee per period, not tied to usage.
	Flat Model = "flat"
	// PerUnit prices every billable unit at one price.
	PerUnit Model = "per_unit"
	// Graduated prices only the units inside each tier at that tier's price.
	Graduated Model = "graduated"
	// Volume prices all units at the price of the tier that holds the total.
	Volume Model = "volume"
)

// Tier is one price band. A tier covers billable units in
// (previous UpTo, UpTo]; the first tier starts at 0. UpTo is nil on the
// last tier, which is open-ended.
type Tier struct {
	UpTo      *decimal.Decimal
	UnitPrice decimal.Decimal
}

// Component is one price component of a plan version. Prices and amounts
// are in major currency units (MR-2).
type Component struct {
	ID       string
	Name     string
	MeterKey string // empty for Flat
	Model    Model
	// Amount is the fee for a full period (Flat only).
	Amount decimal.Decimal
	// UnitPrice is the price per billable unit (PerUnit only).
	UnitPrice decimal.Decimal
	// Tiers are the price bands (Graduated and Volume only).
	Tiers []Tier
	// Included is the free allowance per full period, applied before tiers
	// (FR-PLN-04). Usage models only.
	Included decimal.Decimal
}

// PlanVersion is the immutable price list rated for one period part.
type PlanVersion struct {
	ID         string
	Components []Component
	// MinimumCommit is the least a full period's usage lines may cost, in
	// major units (FR-PLN-05). Nil means no commit.
	MinimumCommit *decimal.Decimal
}

// Period is a billing period, [Start, End). It is the denominator of
// every proration.
type Period struct {
	Start, End time.Time
}

// Part is the stretch [Start, End) of the period rated with one plan
// version. A mid-period plan change gives two parts (FR-PLN-07).
type Part struct {
	Start, End time.Time
	Version    PlanVersion
	// Usage maps a meter key to the quantity metered in this part. A meter
	// with no entry has usage 0.
	Usage map[string]decimal.Decimal
}

// Input is everything a rating needs.
type Input struct {
	Currency money.Currency
	Period   Period
	Parts    []Part
}

// LineKind is the kind of an invoice line.
type LineKind string

const (
	LineUsage   LineKind = "usage"
	LineFlat    LineKind = "flat"
	LineMinimum LineKind = "minimum"
)

// Line is one rated invoice line.
type Line struct {
	Kind          LineKind
	PartStart     time.Time
	PartEnd       time.Time
	PlanVersionID string
	ComponentID   string // empty for minimum lines
	MeterKey      string // empty for flat and minimum lines
	Description   string
	// Quantity is the metered usage before the allowance for usage lines,
	// and 1 for flat and minimum lines.
	Quantity    decimal.Decimal
	AmountMinor int64
	// Steps explain the calculation (FR-EXP-01).
	Steps []Step
}

// Step is one step of a line's calculation. Values are exact: a decimal
// when it terminates, else a fraction such as "1000000/3".
type Step struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
	Value  string `json:"value"`
}

// Result is a rated period: lines in order, and their sum (MR-4).
type Result struct {
	Lines      []Line
	TotalMinor int64
}
