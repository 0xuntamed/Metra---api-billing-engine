package meter

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/meter/meterdb"
	"github.com/untamedbilal/metra/internal/platform/pagecursor"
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

// WindowEvent is one event behind an aggregation.
type WindowEvent struct {
	ID         uuid.UUID
	EventID    string
	EventType  string
	OccurredAt time.Time
	IngestedAt time.Time
	Properties json.RawMessage
}

// ListEvents pages through exactly the events Aggregate selects for m over
// w, in (occurred_at, id) order (FR-EXP-02). cursor is the next cursor of
// the previous page, or empty; the returned cursor is empty on the last page.
func (s *Service) ListEvents(ctx context.Context, tenantID uuid.UUID, m Meter, w Window, cursor string, limit int) ([]WindowEvent, string, error) {
	if limit < 1 || limit > 1000 {
		return nil, "", validate.Errorf("limit", "must be 1 to 1000")
	}
	sets, err := filterSets(m.Filters)
	if err != nil {
		return nil, "", fmt.Errorf("list %s: %w", m.Key, err)
	}
	afterAt, afterID := w.From, uuid.Nil
	if cursor != "" {
		if afterAt, afterID, err = pagecursor.Decode(cursor); err != nil {
			return nil, "", validate.Errorf("cursor", "is not valid")
		}
	}
	rows, err := s.q.ListWindowEvents(ctx, meterdb.ListWindowEventsParams{
		TenantID:           tenantID,
		CustomerExternalID: w.CustomerExternalID,
		EventType:          m.EventType,
		FromTime:           w.From,
		ToTime:             w.To,
		Cutoff:             w.Cutoff,
		FilterSets:         sets,
		AfterOccurredAt:    afterAt,
		AfterID:            afterID,
		PageLimit:          int32(limit + 1), //nolint:gosec // limit is at most 1000
	})
	if err != nil {
		return nil, "", fmt.Errorf("list %s: %w", m.Key, err)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = pagecursor.Encode(rows[limit-1].OccurredAt, rows[limit-1].ID)
	}
	out := make([]WindowEvent, len(rows))
	for i, r := range rows {
		out[i] = WindowEvent{ID: r.ID, EventID: r.EventID, EventType: r.EventType,
			OccurredAt: r.OccurredAt, IngestedAt: r.IngestedAt, Properties: r.Properties}
	}
	return out, next, nil
}
