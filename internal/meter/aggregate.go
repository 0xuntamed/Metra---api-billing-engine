package meter

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/meter/meterdb"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

// Window selects the events a meter aggregates. Invoice lineage stores
// exactly these fields so the query can be re-run (FR-INV-07).
type Window struct {
	CustomerExternalID string
	// From and To bound occurred_at: From <= occurred_at < To.
	From, To time.Time
	// Cutoff, when set, keeps only events with ingested_at <= Cutoff (TL-4).
	Cutoff *time.Time
}

// Usage is the result of aggregating one meter over one window.
type Usage struct {
	Value decimal.Decimal
	// Matched counts the events that contributed to Value.
	Matched int64
	// IgnoredMissing and IgnoredInvalid count selected events whose value
	// property was absent or of the wrong JSON type (FR-MTR-05).
	IgnoredMissing int64
	IgnoredInvalid int64
}

// Aggregate computes m over w from the raw event log.
func (s *Service) Aggregate(ctx context.Context, tenantID uuid.UUID, m Meter, w Window) (Usage, error) {
	if err := validate.Text("customer_id", w.CustomerExternalID, 255); err != nil {
		return Usage{}, err
	}
	if !w.From.Before(w.To) {
		return Usage{}, validate.Errorf("window", "from must be before to")
	}
	sets, err := filterSets(m.Filters)
	if err != nil {
		return Usage{}, fmt.Errorf("aggregate %s: %w", m.Key, err)
	}

	switch m.Aggregation {
	case Count:
		n, err := s.q.AggregateCount(ctx, meterdb.AggregateCountParams{
			TenantID:           tenantID,
			CustomerExternalID: w.CustomerExternalID,
			EventType:          m.EventType,
			FromTime:           w.From,
			ToTime:             w.To,
			Cutoff:             w.Cutoff,
			FilterSets:         sets,
		})
		if err != nil {
			return Usage{}, fmt.Errorf("aggregate %s: %w", m.Key, err)
		}
		return Usage{Value: decimal.NewFromInt(n), Matched: n}, nil
	case Sum:
		r, err := s.q.AggregateSum(ctx, valueParams(tenantID, m, w, sets))
		if err != nil {
			return Usage{}, fmt.Errorf("aggregate %s: %w", m.Key, err)
		}
		return Usage(r), nil
	case Max:
		r, err := s.q.AggregateMax(ctx, meterdb.AggregateMaxParams(valueParams(tenantID, m, w, sets)))
		if err != nil {
			return Usage{}, fmt.Errorf("aggregate %s: %w", m.Key, err)
		}
		return Usage(r), nil
	case UniqueCount:
		r, err := s.q.AggregateUniqueCount(ctx, meterdb.AggregateUniqueCountParams(valueParams(tenantID, m, w, sets)))
		if err != nil {
			return Usage{}, fmt.Errorf("aggregate %s: %w", m.Key, err)
		}
		return Usage(r), nil
	default:
		return Usage{}, fmt.Errorf("aggregate %s: unknown aggregation %q", m.Key, m.Aggregation)
	}
}

// valueParams is the shared parameter set of the sum, max, and unique_count
// queries; sqlc generates one identical struct per query.
func valueParams(tenantID uuid.UUID, m Meter, w Window, sets [][]byte) meterdb.AggregateSumParams {
	return meterdb.AggregateSumParams{
		ValueProperty:      m.ValueProperty,
		TenantID:           tenantID,
		CustomerExternalID: w.CustomerExternalID,
		EventType:          m.EventType,
		FromTime:           w.From,
		ToTime:             w.To,
		Cutoff:             w.Cutoff,
		FilterSets:         sets,
	}
}
