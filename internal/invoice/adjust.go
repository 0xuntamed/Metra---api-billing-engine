package invoice

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice/invoicedb"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/money"
	"github.com/untamedbilal/metra/internal/rating"
)

const kindAdjustment = "adjustment"

// minimumKey stands for a period part's minimum-commit top-up, which has no
// price component of its own.
const minimumKey = "minimum"

// adjustments bills late events (FR-INV-10). For every month before period
// that has a live finalized invoice and, per ingest's marks, events newer
// than the latest cutoff that billed it (ADR-0009), it re-rates each period
// part under the part's original plan version (TL-1) with usage recomputed
// at cutoff, and compares with what was already
// billed: the original invoice plus adjustments on later finalized,
// non-voided invoices. Each component whose amount changed gets one
// adjustment line, so the adjustment is rate(all usage) - rate(usage already
// billed), never the late events rated alone (TL-3). A usage component
// whose quantity did not change gets no line (TL-3a).
func (s *Service) adjustments(ctx context.Context, tenantID uuid.UUID, cust customer.Customer, cur money.Currency, before ingest.Month, cutoff time.Time) ([]Line, error) {
	months, err := s.q.ListLatePeriods(ctx, invoicedb.ListLatePeriodsParams{
		TenantID: tenantID, CustomerExternalID: cust.ExternalID, Before: before.Time(),
	})
	if err != nil {
		return nil, fmt.Errorf("late periods: %w", err)
	}
	var out []Line
	for _, month := range months {
		origID, err := s.q.GetLiveInvoiceID(ctx, invoicedb.GetLiveInvoiceIDParams{
			TenantID: tenantID, CustomerID: cust.ID, PeriodStart: month,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			continue // voided and not replaced: the replacement draft counts the events itself
		}
		if err != nil {
			return nil, fmt.Errorf("live invoice: %w", err)
		}
		orig, err := s.Get(ctx, tenantID, origID)
		if err != nil {
			return nil, err
		}
		billed, err := s.q.ListBilledAdjustments(ctx, invoicedb.ListBilledAdjustmentsParams{TenantID: tenantID, AdjustsInvoiceID: &origID})
		if err != nil {
			return nil, fmt.Errorf("billed adjustments: %w", err)
		}
		lines := slices.Clone(orig.Lines)
		for _, r := range billed {
			l, err := lineFromRow(r)
			if err != nil {
				return nil, err
			}
			lines = append(lines, l)
		}
		adj, err := s.adjustPeriod(ctx, tenantID, cust, cur, orig, lines, cutoff)
		if err != nil {
			return nil, fmt.Errorf("adjust %s: %w", ingest.MonthOf(month), err)
		}
		out = append(out, adj...)
	}
	return out, nil
}

type billKey struct {
	partStart time.Time
	component string // price component ID, or minimumKey
}

func componentKey(id *uuid.UUID) string {
	if id == nil {
		return minimumKey
	}
	return id.String()
}

// part is one stretch of the original period with what was billed for it.
type part struct {
	start, end time.Time
	versionID  uuid.UUID
	usage      []Line // the original usage lines, for their lineage
}

// adjustPeriod compares a fresh rating of one finalized invoice's period
// with everything billed for it so far and returns the difference as lines.
func (s *Service) adjustPeriod(ctx context.Context, tenantID uuid.UUID, cust customer.Customer, cur money.Currency, orig Invoice, billed []Line, cutoff time.Time) ([]Line, error) {
	amounts := map[billKey]int64{}
	quantities := map[billKey]decimal.Decimal{}
	parts := map[time.Time]*part{}
	for _, l := range billed {
		k := billKey{l.PartStart.UTC(), componentKey(l.ComponentID)}
		amounts[k] += l.AmountMinor
		if l.MeterKey != "" {
			quantities[k] = quantities[k].Add(l.Quantity) // adjustment quantities are deltas
		}
		if l.Kind == kindAdjustment {
			continue
		}
		p, ok := parts[k.partStart]
		if !ok {
			p = &part{start: l.PartStart, end: l.PartEnd, versionID: l.PlanVersionID}
			parts[k.partStart] = p
		}
		if l.Kind == string(rating.LineUsage) {
			p.usage = append(p.usage, l)
		}
	}

	starts := make([]time.Time, 0, len(parts))
	for t := range parts {
		starts = append(starts, t)
	}
	slices.SortFunc(starts, time.Time.Compare)
	label := orig.PeriodStart.UTC().Format("2006-01")

	var out []Line
	for _, start := range starts {
		p := parts[start]
		version, err := s.plans.VersionByID(ctx, tenantID, p.versionID)
		if err != nil {
			return nil, err
		}
		usage := map[string]decimal.Decimal{}
		lineages := map[string]*Lineage{}
		for _, ul := range p.usage {
			if ul.Lineage == nil {
				continue
			}
			lm := ul.Lineage.Meter
			m := meter.Meter{ID: lm.ID, Key: lm.Key, EventType: lm.EventType, Aggregation: meter.Aggregation(lm.Aggregation), ValueProperty: lm.ValueProperty, Filters: lm.Filters}
			u, err := s.meters.Aggregate(ctx, tenantID, m, meter.Window{CustomerExternalID: cust.ExternalID, From: p.start, To: p.end, Cutoff: &cutoff})
			if err != nil {
				return nil, err
			}
			usage[lm.Key] = u.Value
			lin := *ul.Lineage
			lin.CutoffAt = cutoff // TL-3a: the original window, the new cutoff
			lineages[lm.Key] = &lin
		}
		res, err := rating.Rate(rating.Input{
			Currency: cur,
			Period:   rating.Period{Start: orig.PeriodStart, End: orig.PeriodEnd},
			Parts:    []rating.Part{{Start: p.start, End: p.end, Version: version.Rating(), Usage: usage}},
		})
		if err != nil {
			return nil, err
		}

		seen := map[billKey]bool{}
		for _, rl := range res.Lines {
			l, err := fromRating(rl)
			if err != nil {
				return nil, err
			}
			k := billKey{start, componentKey(l.ComponentID)}
			seen[k] = true
			delta := l.AmountMinor - amounts[k]
			adj := Line{
				Kind: kindAdjustment, Description: fmt.Sprintf("Adjustment for %s: %s", label, l.Description),
				PartStart: p.start, PartEnd: p.end, PlanVersionID: p.versionID, ComponentID: l.ComponentID,
				AdjustsInvoiceID: &orig.ID, Quantity: decimal.NewFromInt(1), AmountMinor: delta,
			}
			if l.Kind == string(rating.LineUsage) {
				prior := quantities[k]
				if l.Quantity.Equal(prior) {
					continue // TL-3a: nothing changed
				}
				adj.MeterKey, adj.Quantity, adj.PriorQuantity = l.MeterKey, l.Quantity.Sub(prior), &prior
				adj.Lineage = lineages[l.MeterKey]
			} else if delta == 0 {
				continue
			}
			adj.Steps = append(slices.Clone(l.Steps),
				rating.Step{Name: "already billed", Detail: "minor units billed for this line so far", Value: fmt.Sprint(amounts[k])},
				rating.Step{Name: "adjustment", Detail: "rate(all usage) - rate(usage already billed) (TL-3)", Value: fmt.Sprint(delta)})
			out = append(out, adj)
		}

		// A top-up billed before but no longer due is reversed.
		k := billKey{start, minimumKey}
		if !seen[k] && amounts[k] != 0 {
			out = append(out, Line{
				Kind: kindAdjustment, Description: fmt.Sprintf("Adjustment for %s: Minimum commit top-up", label),
				PartStart: p.start, PartEnd: p.end, PlanVersionID: p.versionID, AdjustsInvoiceID: &orig.ID,
				Quantity: decimal.NewFromInt(1), AmountMinor: -amounts[k],
				Steps: []rating.Step{
					{Name: "already billed", Detail: "minor units billed for the top-up so far", Value: fmt.Sprint(amounts[k])},
					{Name: "adjustment", Detail: "usage now reaches the commit: the top-up is reversed", Value: fmt.Sprint(-amounts[k])},
				},
			})
		}
	}
	return out, nil
}

func addMinor(a, b int64) (int64, error) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, money.ErrOverflow
	}
	return a + b, nil
}
