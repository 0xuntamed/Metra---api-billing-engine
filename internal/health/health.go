// Package health reads what the dashboard's health view shows (FR-UI-06,
// ADR-0012): ingest outcomes over time, how far each meter's rollups are
// behind, and the reconciliation checks made at finalize.
package health

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/health/healthdb"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

// Bucket is the ingest outcomes counted in [Start, Start + granularity).
type Bucket struct {
	Start                                        time.Time
	Accepted, Duplicate, Conflict, Invalid, Late int64
}

// granularities are the bucket sizes, each with the longest range it may
// cover.
var granularities = map[string]struct{ size, span time.Duration }{
	"minute": {time.Minute, 48 * time.Hour},
	"hour":   {time.Hour, 90 * 24 * time.Hour},
	"day":    {24 * time.Hour, 400 * 24 * time.Hour},
}

// MeterLag is one meter's rollup progress (ADR-0008).
type MeterLag struct {
	Meter string
	// RolledUpThrough is when the meter's rollups last caught up; nil if
	// they never have.
	RolledUpThrough *time.Time
	// PendingEvents are past the meter's cursor, counted up to 10,001.
	PendingEvents int64
	// LagSeconds is the age of the oldest pending event; 0 when none.
	LagSeconds int64
}

// Check is one INV-3 check made at finalize.
type Check struct {
	InvoiceID  uuid.UUID
	CustomerID string
	Period     ingest.Month
	CutoffAt   time.Time
	Outcome    string
	Detail     string
	CheckedAt  time.Time
}

// Pipeline is the state of rollups and reconciliation.
type Pipeline struct {
	AsOf   time.Time
	Meters []MeterLag
	// ChecksOK and ChecksMismatch count the last 30 days.
	ChecksOK       int64
	ChecksMismatch int64
	// RecentChecks are the latest 20, newest first.
	RecentChecks []Check
}

type Service struct {
	q *healthdb.Queries
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{q: healthdb.New(pool)}
}

// Ingest returns the tenant's ingest outcomes in [from, to), by minute,
// hour, or day. Buckets with nothing in them are left out.
func (s *Service) Ingest(ctx context.Context, tenantID uuid.UUID, from, to time.Time, granularity string) ([]Bucket, error) {
	g, ok := granularities[granularity]
	if !ok {
		return nil, validate.Errorf("granularity", "must be minute, hour, or day")
	}
	if !from.Before(to) {
		return nil, validate.Errorf("from", "must be before to")
	}
	if to.Sub(from) > g.span {
		return nil, validate.Errorf("to", "a %s series covers at most %s", granularity, g.span)
	}
	rows, err := s.q.IngestBuckets(ctx, healthdb.IngestBucketsParams{
		Bucket: pgtype.Interval{Microseconds: g.size.Microseconds(), Valid: true}, TenantID: tenantID, FromTime: from, ToTime: to,
	})
	if err != nil {
		return nil, fmt.Errorf("ingest stats: %w", err)
	}
	out := make([]Bucket, len(rows))
	for i, r := range rows {
		out[i] = Bucket(r)
	}
	return out, nil
}

// Pipeline returns each meter's rollup lag and the recent reconciliation
// checks.
func (s *Service) Pipeline(ctx context.Context, tenantID uuid.UUID) (Pipeline, error) {
	now, err := s.q.DBNow(ctx)
	if err != nil {
		return Pipeline{}, fmt.Errorf("database clock: %w", err)
	}
	p := Pipeline{AsOf: now}
	lags, err := s.q.MeterLag(ctx, tenantID)
	if err != nil {
		return Pipeline{}, fmt.Errorf("meter lag: %w", err)
	}
	p.Meters = make([]MeterLag, len(lags))
	for i, l := range lags {
		p.Meters[i] = MeterLag{Meter: l.Key, RolledUpThrough: l.ThroughAt, PendingEvents: l.Pending, LagSeconds: l.LagSeconds}
	}
	counts, err := s.q.CheckCounts(ctx, healthdb.CheckCountsParams{TenantID: tenantID, Since: now.Add(-30 * 24 * time.Hour)})
	if err != nil {
		return Pipeline{}, fmt.Errorf("check counts: %w", err)
	}
	p.ChecksOK, p.ChecksMismatch = counts.Ok, counts.Mismatch
	recent, err := s.q.RecentChecks(ctx, healthdb.RecentChecksParams{TenantID: tenantID, Lim: 20})
	if err != nil {
		return Pipeline{}, fmt.Errorf("recent checks: %w", err)
	}
	p.RecentChecks = make([]Check, len(recent))
	for i, r := range recent {
		c := Check{
			InvoiceID: r.InvoiceID, CustomerID: r.CustomerExternalID, Period: ingest.MonthOf(r.PeriodStart),
			CutoffAt: r.CutoffAt, Outcome: r.Outcome, CheckedAt: r.CheckedAt,
		}
		if r.Detail != nil {
			c.Detail = *r.Detail
		}
		p.RecentChecks[i] = c
	}
	return p, nil
}
