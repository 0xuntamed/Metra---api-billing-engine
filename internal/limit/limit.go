// Package limit answers "how much has this customer used, and how close is
// it to its limits?" (FR-LIM-01..03). It reads rollups plus the events the
// rollups have not seen yet, so answers are current and cheap. It also
// raises threshold.reached webhooks from inside the aggregator's batches.
package limit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/aggregate"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/limit/limitdb"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/outbox"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

// Entitlement is a customer's usage of a meter this calendar month and its
// limits (FR-LIM-01). Remaining is hard limit minus usage, never below 0.
type Entitlement struct {
	MeterKey    string
	Aggregation meter.Aggregation
	PeriodStart time.Time
	PeriodEnd   time.Time
	Used        decimal.Decimal
	SoftLimit   *decimal.Decimal
	HardLimit   *decimal.Decimal
	Remaining   *decimal.Decimal
	SoftReached bool
	HardReached bool
	AsOf        time.Time
}

// Point is one bucket of a usage series.
type Point struct {
	Start  time.Time
	Value  decimal.Decimal
	Events int64
}

type Service struct {
	pool      *pgxpool.Pool
	q         *limitdb.Queries
	meters    *meter.Service
	customers *customer.Service
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, q: limitdb.New(pool), meters: meter.NewService(pool), customers: customer.NewService(pool)}
}

// Entitlement returns the current month's usage and limits for a customer
// and meter. Rollups, the cursor, and the recent events are read in one
// snapshot, so nothing is counted twice or missed.
func (s *Service) Entitlement(ctx context.Context, tenantID uuid.UUID, customerExternalID, meterKey string) (Entitlement, error) {
	m, err := s.lookup(ctx, tenantID, customerExternalID, meterKey)
	if err != nil {
		return Entitlement{}, err
	}
	if m.Aggregation == meter.UniqueCount {
		return Entitlement{}, validate.Errorf("meter", "entitlements need a count, sum, or max meter; unique_count rollups do not add up (FR-AGG-05)")
	}

	var ent Entitlement
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.ForceCustomPlans(ctx); err != nil {
			return err
		}
		now, err := q.DBNow(ctx)
		if err != nil {
			return err
		}
		month := ingest.MonthOf(now)
		from, to := month.Time(), month.Add(1).Time()
		used, err := usage(ctx, q, tenantID, customerExternalID, m, from, to)
		if err != nil {
			return err
		}
		ent = Entitlement{MeterKey: m.Key, Aggregation: m.Aggregation, PeriodStart: from, PeriodEnd: to, Used: used, AsOf: now}

		limits, err := q.CustomerLimitsAt(ctx, limitdb.CustomerLimitsAtParams{
			TenantID: tenantID, MeterID: m.ID, CustomerExternalID: customerExternalID, At: now,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // no limits on this meter in the customer's plan
		}
		if err != nil {
			return fmt.Errorf("limits: %w", err)
		}
		ent.SoftLimit, ent.HardLimit = limits.SoftLimit, limits.HardLimit
		if ent.SoftLimit != nil {
			ent.SoftReached = used.GreaterThanOrEqual(*ent.SoftLimit)
		}
		if ent.HardLimit != nil {
			ent.HardReached = used.GreaterThanOrEqual(*ent.HardLimit)
			remaining := decimal.Max(ent.HardLimit.Sub(used), decimal.Zero)
			ent.Remaining = &remaining
		}
		return nil
	})
	return ent, err
}

// usage is rollups over [from, to) plus the events past the meter's cursor.
func usage(ctx context.Context, q *limitdb.Queries, tenantID uuid.UUID, customer string, m meter.Meter, from, to time.Time) (decimal.Decimal, error) {
	through, err := q.CursorXID(ctx, limitdb.CursorXIDParams{TenantID: tenantID, MeterID: m.ID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return decimal.Zero, fmt.Errorf("cursor: %w", err)
	}
	rolled, err := q.RollupTotals(ctx, limitdb.RollupTotalsParams{
		TenantID: tenantID, MeterID: m.ID, CustomerExternalID: customer, FromTime: from, ToTime: to,
	})
	if err != nil {
		return decimal.Zero, fmt.Errorf("rollup totals: %w", err)
	}
	sets, err := meter.FilterSets(m)
	if err != nil {
		return decimal.Zero, err
	}
	recent, err := q.RecentDelta(ctx, limitdb.RecentDeltaParams{
		ValueProperty: m.ValueProperty, TenantID: tenantID, AfterXid: through, CustomerExternalID: customer,
		EventType: m.EventType, FromTime: from, ToTime: to, FilterSets: sets,
	})
	if err != nil {
		return decimal.Zero, fmt.Errorf("recent events: %w", err)
	}
	switch m.Aggregation {
	case meter.Count:
		return decimal.NewFromInt(rolled.EventCount + recent.EventCount), nil
	case meter.Sum:
		return rolled.SumValue.Add(recent.SumValue), nil
	default: // max
		return decimal.Max(rolled.MaxValue, recent.MaxValue), nil
	}
}

// Usage returns a customer's usage of a meter over [from, to) from rollups,
// by hour or day. unique_count meters support hours only: distinct values
// cannot be added across hours (FR-AGG-05).
func (s *Service) Usage(ctx context.Context, tenantID uuid.UUID, customerExternalID, meterKey string, from, to time.Time, granularity string) ([]Point, error) {
	m, err := s.lookup(ctx, tenantID, customerExternalID, meterKey)
	if err != nil {
		return nil, err
	}
	if granularity != "hour" && granularity != "day" {
		return nil, validate.Errorf("granularity", "must be hour or day")
	}
	if m.Aggregation == meter.UniqueCount && granularity != "hour" {
		return nil, validate.Errorf("granularity", "unique_count meters support hour only")
	}
	if !from.Before(to) || to.Sub(from) > 400*24*time.Hour {
		return nil, validate.Errorf("from", "must be before to, at most 400 days apart")
	}
	rows, err := s.q.UsageSeries(ctx, limitdb.UsageSeriesParams{
		Granularity: granularity, TenantID: tenantID, MeterID: m.ID, CustomerExternalID: customerExternalID,
		FromTime: from, ToTime: to,
	})
	if err != nil {
		return nil, fmt.Errorf("usage series: %w", err)
	}
	out := make([]Point, len(rows))
	for i, r := range rows {
		p := Point{Start: r.Bucket, Events: r.EventCount}
		switch m.Aggregation {
		case meter.Count:
			p.Value = decimal.NewFromInt(r.EventCount)
		case meter.Sum:
			p.Value = r.SumValue
		case meter.Max:
			p.Value = r.MaxValue
		default:
			p.Value = decimal.NewFromInt(r.UniqueCount)
		}
		out[i] = p
	}
	return out, nil
}

// lookup returns the meter, after checking the customer exists: an unknown
// customer is an error, not a customer with no usage and no limits, which a
// caller gating on entitlements would let through.
func (s *Service) lookup(ctx context.Context, tenantID uuid.UUID, customerExternalID, meterKey string) (meter.Meter, error) {
	if _, err := s.customers.Get(ctx, tenantID, customerExternalID); err != nil {
		return meter.Meter{}, err
	}
	return s.meters.Get(ctx, tenantID, meterKey)
}

// thresholdData is the data of a threshold.reached webhook.
type thresholdData struct {
	CustomerID  string          `json:"customer_id"`
	Meter       string          `json:"meter"`
	Level       string          `json:"level"`
	Limit       decimal.Decimal `json:"limit"`
	Used        decimal.Decimal `json:"used"`
	PeriodStart time.Time       `json:"period_start"`
}

// Thresholds returns the aggregator hook that raises threshold.reached
// (FR-WHK-01, FR-LIM-02). It runs inside the batch transaction, after the
// rollups are written, so the alert and the usage that caused it commit
// together, and each level fires once per customer, meter, and month.
func Thresholds() func(ctx context.Context, tx pgx.Tx, b aggregate.Batch) error {
	return func(ctx context.Context, tx pgx.Tx, b aggregate.Batch) error {
		if b.Meter.Aggregation == meter.UniqueCount {
			return nil
		}
		q := limitdb.New(tx)
		limits, err := q.MeterLimitsAt(ctx, limitdb.MeterLimitsAtParams{
			TenantID: b.TenantID, AfterXid: b.AfterXID, UptoXid: b.UptoXID, EventType: b.Meter.EventType,
			MeterID: b.Meter.ID, At: b.At,
		})
		if err != nil {
			return fmt.Errorf("meter limits: %w", err)
		}
		month := ingest.MonthOf(b.At)
		for _, l := range limits {
			rolled, err := q.RollupTotals(ctx, limitdb.RollupTotalsParams{
				TenantID: b.TenantID, MeterID: b.Meter.ID, CustomerExternalID: l.CustomerExternalID,
				FromTime: month.Time(), ToTime: month.Add(1).Time(),
			})
			if err != nil {
				return err
			}
			used := rolled.SumValue
			switch b.Meter.Aggregation {
			case meter.Count:
				used = decimal.NewFromInt(rolled.EventCount)
			case meter.Max:
				used = rolled.MaxValue
			}
			for level, limit := range map[string]*decimal.Decimal{"soft": l.SoftLimit, "hard": l.HardLimit} {
				if limit == nil || used.LessThan(*limit) {
					continue
				}
				first, err := q.RecordThreshold(ctx, limitdb.RecordThresholdParams{
					TenantID: b.TenantID, CustomerExternalID: l.CustomerExternalID, MeterID: b.Meter.ID,
					PeriodStart: month.Time(), Level: level,
				})
				if err != nil {
					return fmt.Errorf("record threshold: %w", err)
				}
				if first == 0 {
					continue
				}
				if _, err := outbox.Enqueue(ctx, tx, b.TenantID, outbox.EventThresholdReached, thresholdData{
					CustomerID: l.CustomerExternalID, Meter: b.Meter.Key, Level: level, Limit: *limit, Used: used,
					PeriodStart: month.Time(),
				}); err != nil {
					return err
				}
			}
		}
		return nil
	}
}
