package invoice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice/invoicedb"
	"github.com/untamedbilal/metra/internal/plan"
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
