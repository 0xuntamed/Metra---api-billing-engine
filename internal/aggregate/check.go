package aggregate

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/aggregate/aggregatedb"
	"github.com/untamedbilal/metra/internal/meter"
)

// Checker compares rollups with raw events (INV-3).
type Checker struct {
	pool *pgxpool.Pool
	q    *aggregatedb.Queries
}

func NewChecker(pool *pgxpool.Pool) *Checker {
	return &Checker{pool: pool, q: aggregatedb.New(pool)}
}

// Check verifies, for one customer and window, that the rollups of each
// count, sum, and max meter have seen every event ingested by cutoff (else
// ErrRollupsBehind) and equal the raw events they cover, hour by hour (else
// ErrMismatch). unique_count meters are skipped: their rollups are display
// only (FR-AGG-05). It reads in one snapshot, so a rollup and the cursor
// that says what it covers are always consistent.
func (c *Checker) Check(ctx context.Context, tenantID uuid.UUID, customerExternalID string, meters []meter.Meter, from, to, cutoff time.Time) error {
	return pgx.BeginTxFunc(ctx, c.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := c.q.WithTx(tx)
		if err := q.ForceCustomPlans(ctx); err != nil {
			return err
		}
		for _, m := range meters {
			if m.Aggregation == meter.UniqueCount {
				continue
			}
			cur, err := q.GetCursor(ctx, aggregatedb.GetCursorParams{TenantID: tenantID, MeterID: m.ID})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("read cursor: %w", err)
			}
			behind, err := q.UnrolledEventsExist(ctx, aggregatedb.UnrolledEventsExistParams{
				TenantID: tenantID, ThroughXid: cur.ThroughXid, CustomerExternalID: customerExternalID,
				EventType: m.EventType, FromTime: from, ToTime: to, Cutoff: cutoff,
			})
			if err != nil {
				return fmt.Errorf("check cursor: %w", err)
			}
			if behind {
				return fmt.Errorf("%w (meter %s)", ErrRollupsBehind, m.Key)
			}
			if err := c.compare(ctx, q, tenantID, customerExternalID, m, from, to, cur.ThroughXid); err != nil {
				return err
			}
		}
		return nil
	})
}

type hourly struct {
	events, values int64
	sum, max       decimal.Decimal
}

func (c *Checker) compare(ctx context.Context, q *aggregatedb.Queries, tenantID uuid.UUID, customer string, m meter.Meter, from, to time.Time, through int64) error {
	sets, err := meter.FilterSets(m)
	if err != nil {
		return err
	}
	raw, err := q.RawHourly(ctx, aggregatedb.RawHourlyParams{
		ValueProperty: m.ValueProperty, TenantID: tenantID, CustomerExternalID: customer, EventType: m.EventType,
		FromTime: from, ToTime: to, ThroughXid: through, FilterSets: sets,
	})
	if err != nil {
		return fmt.Errorf("raw hourly: %w", err)
	}
	rolled, err := q.RollupHourly(ctx, aggregatedb.RollupHourlyParams{
		TenantID: tenantID, MeterID: m.ID, CustomerExternalID: customer, FromTime: from, ToTime: to,
	})
	if err != nil {
		return fmt.Errorf("rollup hourly: %w", err)
	}

	want := map[time.Time]hourly{}
	for _, r := range raw {
		want[r.Hour.UTC()] = hourly{events: r.EventCount, values: r.ValueCount, sum: r.SumValue, max: r.MaxValue}
	}
	got := map[time.Time]hourly{}
	for _, r := range rolled {
		h := hourly{events: r.EventCount, values: r.ValueCount}
		if r.SumValue != nil {
			h.sum = *r.SumValue
		}
		if r.MaxValue != nil {
			h.max = *r.MaxValue
		}
		got[r.Hour.UTC()] = h
	}
	for hour, w := range want {
		g, ok := got[hour]
		if !ok || g.events != w.events || g.values != w.values || !g.sum.Equal(w.sum) || !g.max.Equal(w.max) {
			return fmt.Errorf("%w: meter %s, customer %s, hour %s: rollup %+v, raw events %+v",
				ErrMismatch, m.Key, customer, hour.Format(time.RFC3339), g, w)
		}
	}
	for hour, g := range got {
		if _, ok := want[hour]; !ok {
			return fmt.Errorf("%w: meter %s, customer %s, hour %s: rollup %+v has no raw events",
				ErrMismatch, m.Key, customer, hour.Format(time.RFC3339), g)
		}
	}
	return nil
}
