package invoice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/money"
	"github.com/untamedbilal/metra/internal/rating"
)

// computed is an invoice computed from events, ready to store.
type computed struct {
	lines     []Line // canonical order, positions set
	total     int64
	canonical []byte
	hash      string
}

// compute is the invoice function of section 1:
// f(events, plan versions, period, cutoff). Usage comes from raw events,
// never rollups (FR-AGG-04), and money from the rating library.
func (s *Service) compute(ctx context.Context, tenantID uuid.UUID, cust customer.Customer, cur money.Currency, period ingest.Month, cutoff time.Time) (computed, error) {
	from, to := period.Time(), period.Add(1).Time()
	parts, err := s.plans.PartsInPeriod(ctx, tenantID, cust.ExternalID, from, to)
	if err != nil {
		return computed{}, err
	}

	type usageKey struct {
		start time.Time
		meter string
	}
	var (
		in       = rating.Input{Currency: cur, Period: rating.Period{Start: from, End: to}}
		docParts = make([]DocPart, 0, len(parts))
		meters   = map[string]meter.Meter{}
		lineages = map[usageKey]*Lineage{}
	)
	for _, p := range parts {
		usage := map[string]decimal.Decimal{}
		for _, c := range p.Version.Components {
			if c.MeterKey == "" {
				continue
			}
			if _, done := usage[c.MeterKey]; done {
				continue
			}
			m, ok := meters[c.MeterKey]
			if !ok {
				if m, err = s.meters.Get(ctx, tenantID, c.MeterKey); err != nil {
					return computed{}, fmt.Errorf("meter %s: %w", c.MeterKey, err)
				}
				meters[c.MeterKey] = m
			}
			// Each part is its own usage window (FR-PLN-08).
			w := meter.Window{CustomerExternalID: cust.ExternalID, From: p.Start, To: p.End, Cutoff: &cutoff}
			u, err := s.meters.Aggregate(ctx, tenantID, m, w)
			if err != nil {
				return computed{}, err
			}
			usage[c.MeterKey] = u.Value
			lineages[usageKey{p.Start, m.Key}] = &Lineage{
				CustomerID: cust.ExternalID,
				Meter: LineageMeter{
					ID: m.ID, Key: m.Key, EventType: m.EventType, Aggregation: string(m.Aggregation),
					ValueProperty: m.ValueProperty, Filters: m.Filters,
				},
				From: p.Start, To: p.End, CutoffAt: cutoff,
			}
		}
		in.Parts = append(in.Parts, rating.Part{Start: p.Start, End: p.End, Version: p.Version.Rating(), Usage: usage})
		docParts = append(docParts, DocPart{Start: p.Start, End: p.End, PlanVersionID: p.Version.ID})
	}

	res, err := rating.Rate(in)
	if err != nil {
		return computed{}, err
	}
	lines := make([]Line, len(res.Lines))
	for i, rl := range res.Lines {
		l, err := fromRating(rl)
		if err != nil {
			return computed{}, err
		}
		if l.Kind == string(rating.LineUsage) {
			l.Lineage = lineages[usageKey{rl.PartStart, rl.MeterKey}]
		}
		lines[i] = l
	}

	// Late events for earlier, finalized periods are billed here as
	// adjustments (FR-INV-10).
	adjustments, err := s.adjustments(ctx, tenantID, cust, cur, period, cutoff)
	if err != nil {
		return computed{}, err
	}
	total := res.TotalMinor
	for _, a := range adjustments {
		if total, err = addMinor(total, a.AmountMinor); err != nil {
			return computed{}, err
		}
	}
	lines = append(lines, adjustments...)
	sortLines(lines)
	for i := range lines {
		lines[i].Position = i
	}

	body, hash, err := Canonical(Doc{
		Currency: cur.Code, CustomerID: cust.ExternalID, PeriodStart: from, PeriodEnd: to,
		CutoffAt: cutoff, Parts: docParts, Lines: lines, TotalMinor: total,
	})
	if err != nil {
		return computed{}, err
	}
	return computed{lines: lines, total: total, canonical: body, hash: hash}, nil
}

func fromRating(rl rating.Line) (Line, error) {
	versionID, err := uuid.Parse(rl.PlanVersionID)
	if err != nil {
		return Line{}, fmt.Errorf("plan version id %q: %w", rl.PlanVersionID, err)
	}
	l := Line{
		Kind: string(rl.Kind), Description: rl.Description, PartStart: rl.PartStart, PartEnd: rl.PartEnd,
		PlanVersionID: versionID, MeterKey: rl.MeterKey, Quantity: rl.Quantity, AmountMinor: rl.AmountMinor,
		Steps: rl.Steps,
	}
	if rl.ComponentID != "" {
		id, err := uuid.Parse(rl.ComponentID)
		if err != nil {
			return Line{}, fmt.Errorf("component id %q: %w", rl.ComponentID, err)
		}
		l.ComponentID = &id
	}
	return l, nil
}

// customerAndCurrency resolves the invoice's customer and the tenant's
// currency.
func (s *Service) customerAndCurrency(ctx context.Context, tenantID uuid.UUID, externalID string) (customer.Customer, money.Currency, error) {
	cust, err := s.customers.Get(ctx, tenantID, externalID)
	if errors.Is(err, customer.ErrNotFound) {
		return customer.Customer{}, money.Currency{}, fmt.Errorf("customer %q: %w", externalID, ErrNotFound)
	}
	if err != nil {
		return customer.Customer{}, money.Currency{}, err
	}
	tenant, err := s.tenants.GetTenant(ctx, tenantID)
	if err != nil {
		return customer.Customer{}, money.Currency{}, err
	}
	cur, ok := money.Lookup(tenant.Currency)
	if !ok {
		return customer.Customer{}, money.Currency{}, fmt.Errorf("tenant currency %q is not in the ISO 4217 table", tenant.Currency)
	}
	return cust, cur, nil
}

// cutoffNow is the database clock minus the settle delay (TL-4), at the
// microsecond precision Postgres stores.
func (s *Service) cutoffNow(ctx context.Context) (time.Time, error) {
	now, err := s.q.DBNow(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("database clock: %w", err)
	}
	return now.Add(-s.settle).UTC().Truncate(time.Microsecond), nil
}
