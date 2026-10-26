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
	"github.com/untamedbilal/metra/internal/plan"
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
	docParts := make([]DocPart, len(parts))
	for i, p := range parts {
		docParts[i] = DocPart{Start: p.Start, End: p.End, PlanVersionID: p.Version.ID}
	}
	priced, err := s.rate(ctx, tenantID, cust, cur, period, cutoff, parts, nil)
	if err != nil {
		return computed{}, err
	}
	lines, total := priced[0].lines, priced[0].total

	// Late events for earlier, finalized periods are billed here as
	// adjustments (FR-INV-10).
	adjustments, err := s.adjustments(ctx, tenantID, cust, cur, period, cutoff)
	if err != nil {
		return computed{}, err
	}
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

// rated is a period's own charges under one choice of plan versions: the
// usage and rating half of an invoice, without adjustments for earlier
// periods.
type rated struct {
	lines []Line // rating order, lineage set on usage lines
	total int64
}

// rate prices the customer's period parts at cutoff once per alternative,
// from one read of the raw events (FR-AGG-04). A nil alternative prices each
// part with its subscribed version. A version prices every part instead,
// keeping the parts' bounds, so flat fees prorate the same (ADR-0011).
// Invoices and the simulator both price through here: there is one rating
// implementation (FR-SIM-04).
func (s *Service) rate(ctx context.Context, tenantID uuid.UUID, cust customer.Customer, cur money.Currency, period ingest.Month, cutoff time.Time, parts []plan.Part, alts ...*plan.Version) ([]rated, error) {
	type usageKey struct {
		start time.Time
		meter string
	}
	var (
		usage    = map[usageKey]decimal.Decimal{}
		lineages = map[usageKey]*Lineage{}
		meters   = map[string]meter.Meter{}
	)
	// read aggregates one meter over one part, once per call.
	read := func(p plan.Part, key string) (decimal.Decimal, error) {
		k := usageKey{p.Start, key}
		if u, ok := usage[k]; ok {
			return u, nil
		}
		m, ok := meters[key]
		if !ok {
			var err error
			if m, err = s.meters.Get(ctx, tenantID, key); err != nil {
				return decimal.Decimal{}, fmt.Errorf("meter %s: %w", key, err)
			}
			meters[key] = m
		}
		// Each part is its own usage window (FR-PLN-08).
		u, err := s.meters.Aggregate(ctx, tenantID, m, meter.Window{CustomerExternalID: cust.ExternalID, From: p.Start, To: p.End, Cutoff: &cutoff})
		if err != nil {
			return decimal.Decimal{}, err
		}
		usage[k] = u.Value
		lineages[k] = &Lineage{
			CustomerID: cust.ExternalID,
			Meter: LineageMeter{
				ID: m.ID, Key: m.Key, EventType: m.EventType, Aggregation: string(m.Aggregation),
				ValueProperty: m.ValueProperty, Filters: m.Filters,
			},
			From: p.Start, To: p.End, CutoffAt: cutoff,
		}
		return u.Value, nil
	}

	from, to := period.Time(), period.Add(1).Time()
	out := make([]rated, len(alts))
	for i, alt := range alts {
		in := rating.Input{Currency: cur, Period: rating.Period{Start: from, End: to}}
		for _, p := range parts {
			version := p.Version
			if alt != nil {
				version = *alt
			}
			u := map[string]decimal.Decimal{}
			for _, c := range version.Components {
				if c.MeterKey == "" {
					continue
				}
				if _, done := u[c.MeterKey]; done {
					continue
				}
				v, err := read(p, c.MeterKey)
				if err != nil {
					return nil, err
				}
				u[c.MeterKey] = v
			}
			in.Parts = append(in.Parts, rating.Part{Start: p.Start, End: p.End, Version: version.Rating(), Usage: u})
		}
		res, err := rating.Rate(in)
		if err != nil {
			return nil, err
		}
		lines := make([]Line, len(res.Lines))
		for j, rl := range res.Lines {
			l, err := fromRating(rl)
			if err != nil {
				return nil, err
			}
			if l.Kind == string(rating.LineUsage) {
				l.Lineage = lineages[usageKey{rl.PartStart, rl.MeterKey}]
			}
			lines[j] = l
		}
		out[i] = rated{lines: lines, total: res.TotalMinor}
	}
	return out, nil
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
	cur, err := s.currency(ctx, tenantID)
	if err != nil {
		return customer.Customer{}, money.Currency{}, err
	}
	return cust, cur, nil
}

// currency is the tenant's currency, the unit of all its amounts.
func (s *Service) currency(ctx context.Context, tenantID uuid.UUID) (money.Currency, error) {
	tenant, err := s.tenants.GetTenant(ctx, tenantID)
	if err != nil {
		return money.Currency{}, err
	}
	cur, ok := money.Lookup(tenant.Currency)
	if !ok {
		return money.Currency{}, fmt.Errorf("tenant currency %q is not in the ISO 4217 table", tenant.Currency)
	}
	return cur, nil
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
