package invoice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice/invoicedb"
	"github.com/untamedbilal/metra/internal/money"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/rating"
)

// ErrNoSubscription means the customer has no subscription in the period,
// so there is nothing to price.
var ErrNoSubscription = errors.New("invoice: the customer has no subscription in the period")

// Priced is a period's own charges under one choice of plan versions.
type Priced struct {
	TotalMinor int64
	Lines      []Line
}

// Price prices the customer's period at cutoff once per alternative, from
// one read of the raw events, the way an invoice is priced (FR-SIM-04). A
// nil alternative prices each part with its subscribed version; a version
// prices every part instead (ADR-0011). Adjustments for earlier periods are
// left out. Price only reads.
func (s *Service) Price(ctx context.Context, tenantID uuid.UUID, customerExternalID string, period ingest.Month, cutoff time.Time, alts ...*plan.Version) ([]Priced, error) {
	cust, cur, err := s.customerAndCurrency(ctx, tenantID, customerExternalID)
	if err != nil {
		return nil, err
	}
	parts, err := s.plans.PartsInPeriod(ctx, tenantID, cust.ExternalID, period.Time(), period.Add(1).Time())
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, ErrNoSubscription
	}
	rs, err := s.rate(ctx, tenantID, cust, cur, period, cutoff, parts, alts...)
	if err != nil {
		return nil, err
	}
	out := make([]Priced, len(rs))
	for i, r := range rs {
		out[i] = Priced{TotalMinor: r.total, Lines: r.lines}
	}
	return out, nil
}

// Billed is what a live finalized invoice billed for its own period.
type Billed struct {
	InvoiceID uuid.UUID
	CutoffAt  time.Time
	// TotalMinor leaves out adjustment lines: they bill earlier periods,
	// under those periods' versions (TL-1).
	TotalMinor int64
}

// BilledFor returns what the customer's live finalized invoice for the
// period billed, and false if the period has none.
func (s *Service) BilledFor(ctx context.Context, tenantID uuid.UUID, customerExternalID string, period ingest.Month) (Billed, bool, error) {
	cust, _, err := s.customerAndCurrency(ctx, tenantID, customerExternalID)
	if err != nil {
		return Billed{}, false, err
	}
	id, err := s.q.GetLiveInvoiceID(ctx, invoicedb.GetLiveInvoiceIDParams{
		TenantID: tenantID, CustomerID: cust.ID, PeriodStart: period.Time(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Billed{}, false, nil
	}
	if err != nil {
		return Billed{}, false, fmt.Errorf("live invoice: %w", err)
	}
	inv, err := s.Get(ctx, tenantID, id)
	if err != nil {
		return Billed{}, false, err
	}
	b := Billed{InvoiceID: inv.ID, CutoffAt: inv.CutoffAt}
	for _, l := range inv.Lines {
		if l.Kind == kindAdjustment {
			continue
		}
		if b.TotalMinor, err = addMinor(b.TotalMinor, l.AmountMinor); err != nil {
			return Billed{}, false, err
		}
	}
	return b, true, nil
}

// Preview is a plan version priced at chosen quantities (FR-UI-02).
type Preview struct {
	Currency   string
	TotalMinor int64
	Lines      []rating.Line
}

// maxUsage bounds a previewed quantity, as plan amounts are bounded.
var maxUsage = decimal.New(1, 15)

// Preview prices a version that need not exist over one whole calendar
// month, at the given usage per meter; meters left out use 0. It is the
// rating invoices use (FR-SIM-04), for the plan editor's live preview, and
// it stores nothing.
func (s *Service) Preview(ctx context.Context, tenantID uuid.UUID, in plan.VersionInput, usage map[string]decimal.Decimal) (Preview, error) {
	cur, err := s.currency(ctx, tenantID)
	if err != nil {
		return Preview{}, err
	}
	v, err := s.plans.CheckVersion(ctx, tenantID, in)
	if err != nil {
		return Preview{}, err
	}
	u := map[string]decimal.Decimal{}
	for _, c := range v.Components {
		if c.MeterKey != "" {
			u[c.MeterKey] = decimal.Zero
		}
	}
	for _, key := range slices.Sorted(maps.Keys(usage)) {
		q, field := usage[key], "usage."+key
		switch _, metered := u[key]; {
		case !metered:
			return Preview{}, validate.Errorf(field, "no component of the version uses meter %q", key)
		case q.IsNegative():
			return Preview{}, validate.Errorf(field, "must not be negative")
		case !q.Equal(q.Round(12)):
			return Preview{}, validate.Errorf(field, "at most 12 decimal places")
		case q.GreaterThan(maxUsage):
			return Preview{}, validate.Errorf(field, "at most %s", maxUsage)
		}
		u[key] = q
	}
	month := ingest.MonthOf(s.now())
	from, to := month.Time(), month.Add(1).Time()
	res, err := rating.Rate(rating.Input{
		Currency: cur, Period: rating.Period{Start: from, End: to},
		Parts: []rating.Part{{Start: from, End: to, Version: v, Usage: u}},
	})
	if errors.Is(err, money.ErrOverflow) {
		return Preview{}, validate.Errorf("usage", "the amounts at these quantities are too large to bill")
	}
	if err != nil {
		return Preview{}, err
	}
	return Preview{Currency: cur.Code, TotalMinor: res.TotalMinor, Lines: res.Lines}, nil
}
