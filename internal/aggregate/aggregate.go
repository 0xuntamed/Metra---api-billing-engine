// Package aggregate keeps hourly rollups of every meter (FR-AGG-01..05) and
// checks them against raw events when an invoice is finalized (INV-3).
// Rollups are a cache for dashboards and limits; invoices never read them.
package aggregate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/aggregate/aggregatedb"
	"github.com/untamedbilal/metra/internal/meter"
)

var (
	// ErrRollupsBehind means the invoice counted events the rollups have
	// not processed yet. It is retryable and not an alert (INV-3a).
	ErrRollupsBehind = errors.New("aggregate: rollups are behind the invoice's events; retry once the aggregator catches up")
	// ErrMismatch means rollups disagree with raw events (INV-3b): an alert.
	ErrMismatch = errors.New("aggregate: rollups do not match raw events")
)

// DefaultBatchSize bounds the events one batch transaction rolls up.
const DefaultBatchSize = 10000

// DefaultHeldBackWarning is how old an open transaction gets before the
// worker warns that it is holding the rollups back.
const DefaultHeldBackWarning = time.Minute

// heldBackWarnEvery spaces out repeated held-back warnings.
const heldBackWarnEvery = time.Minute

type Options struct {
	BatchSize int
	Logger    *slog.Logger
	// OnBatch, when set, runs inside each batch transaction after the
	// rollups are written, for work that must commit with them (threshold
	// alerts, FR-WHK-02).
	OnBatch func(ctx context.Context, tx pgx.Tx, b Batch) error
	// HeldBackWarning is the age at which an open transaction is logged as
	// holding the rollups back. Zero means DefaultHeldBackWarning.
	HeldBackWarning time.Duration
}

// Batch describes one committed unit of aggregator work.
type Batch struct {
	TenantID uuid.UUID
	Meter    meter.Meter
	// At is the database time of the batch's safe point.
	At time.Time
	// The batch rolled up the tenant's events with ingest_xid in
	// (AfterXID, UptoXID].
	AfterXID, UptoXID int64
}

// Worker rolls up events into meter_rollups. Any number of workers may run
// at once: each claims a meter's cursor with SKIP LOCKED (FR-AGG-02).
//
// Progress is tracked by ingest transaction ID, not time (ADR-0008): a
// batch takes events whose transaction ID is below the oldest transaction
// still running. All of those have finished, so no ingest that is still in
// flight can be skipped, whatever the clocks say.
type Worker struct {
	pool    *pgxpool.Pool
	q       *aggregatedb.Queries
	meters  *meter.Service
	batch   int
	log     *slog.Logger
	onBatch func(ctx context.Context, tx pgx.Tx, b Batch) error
	// heldBack is the HeldBackWarning age; warnedAt is the last warning.
	heldBack time.Duration
	warnedAt time.Time
	// failAfterUpsert, set by tests, fails a batch after its rollups are
	// written and before its cursor moves: a crash at the worst moment.
	failAfterUpsert func() error
}

func NewWorker(pool *pgxpool.Pool, opts Options) *Worker {
	w := &Worker{
		pool: pool, q: aggregatedb.New(pool), meters: meter.NewService(pool),
		batch: DefaultBatchSize, log: slog.Default(), onBatch: opts.OnBatch, heldBack: DefaultHeldBackWarning,
	}
	if opts.BatchSize > 0 {
		w.batch = opts.BatchSize
	}
	if opts.HeldBackWarning > 0 {
		w.heldBack = opts.HeldBackWarning
	}
	if opts.Logger != nil {
		w.log = opts.Logger
	}
	return w
}

// RunOnce brings every meter's rollups up to the current safe point. It
// carries on past a failing meter and returns the first error.
func (w *Worker) RunOnce(ctx context.Context) error {
	w.warnIfHeldBack(ctx)
	if err := w.q.EnsureCursors(ctx); err != nil {
		return fmt.Errorf("ensure cursors: %w", err)
	}
	cursors, err := w.q.ListCursors(ctx)
	if err != nil {
		return fmt.Errorf("list cursors: %w", err)
	}
	meters := map[uuid.UUID]meter.Meter{}
	loaded := map[uuid.UUID]bool{}
	var firstErr error
	for _, c := range cursors {
		if !loaded[c.TenantID] {
			list, err := w.meters.List(ctx, c.TenantID)
			if err != nil {
				return err
			}
			for _, m := range list {
				meters[m.ID] = m
			}
			loaded[c.TenantID] = true
		}
		if err := w.catchUp(ctx, c.TenantID, meters[c.MeterID]); err != nil {
			w.log.ErrorContext(ctx, "aggregator batch failed",
				slog.String("tenant_id", c.TenantID.String()), slog.String("meter", meters[c.MeterID].Key),
				slog.String("error", err.Error()))
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// warnIfHeldBack logs the oldest open transaction once it is older than
// the warning age. Until it ends, no meter's rollups move past it and
// finalize answers rollups_behind (ADR-0008). The log names the session's
// pid and age, never its query, which may hold customer data (NFR-06).
func (w *Worker) warnIfHeldBack(ctx context.Context) {
	if !w.warnedAt.IsZero() && time.Since(w.warnedAt) < heldBackWarnEvery {
		return
	}
	open, err := w.q.OldestOpenTransaction(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		w.log.WarnContext(ctx, "read open transactions", slog.String("error", err.Error()))
		return
	}
	age := time.Duration(open.AgeSeconds * float64(time.Second))
	if age < w.heldBack {
		return
	}
	w.warnedAt = time.Now()
	w.log.WarnContext(ctx, "aggregator held back by an open transaction",
		slog.Int("pid", int(open.Pid)), slog.String("age", age.Round(time.Millisecond).String()))
}

// Run calls RunOnce every interval until ctx ends.
func (w *Worker) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
			w.log.ErrorContext(ctx, "aggregator pass failed", slog.String("error", err.Error()))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *Worker) catchUp(ctx context.Context, tenantID uuid.UUID, m meter.Meter) error {
	for {
		done, err := w.step(ctx, tenantID, m)
		if err != nil || done {
			return err
		}
	}
}

// step rolls up one batch for one meter in one transaction: the rollups and
// the cursor move together or not at all.
func (w *Worker) step(ctx context.Context, tenantID uuid.UUID, m meter.Meter) (done bool, err error) {
	err = pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		q := w.q.WithTx(tx)
		// First, before this transaction writes anything (it has no
		// transaction ID of its own yet).
		f, err := q.SafeFrontier(ctx)
		if err != nil {
			return fmt.Errorf("safe frontier: %w", err)
		}
		cur, err := q.ClaimCursor(ctx, aggregatedb.ClaimCursorParams{TenantID: tenantID, MeterID: m.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			done = true // another worker holds this meter
			return nil
		}
		if err != nil {
			return fmt.Errorf("claim cursor: %w", err)
		}

		safe := f.Frontier - 1
		if cur.ThroughXid >= safe {
			done = true
			return q.AdvanceCursor(ctx, aggregatedb.AdvanceCursorParams{
				ThroughXid: cur.ThroughXid, ThroughAt: f.At, TenantID: tenantID, MeterID: m.ID,
			})
		}
		upto, err := q.BatchUpperXID(ctx, aggregatedb.BatchUpperXIDParams{
			TenantID: tenantID, AfterXid: cur.ThroughXid, Frontier: f.Frontier, BatchSize: int32(w.batch), //nolint:gosec // small
		})
		if errors.Is(err, pgx.ErrNoRows) {
			upto = safe
		} else if err != nil {
			return fmt.Errorf("batch bound: %w", err)
		}

		sets, err := meter.FilterSets(m)
		if err != nil {
			return err
		}
		if m.Aggregation == meter.UniqueCount {
			err = q.RollupUniqueHours(ctx, aggregatedb.RollupUniqueHoursParams{
				TenantID: tenantID, MeterID: m.ID, ValueProperty: m.ValueProperty, AfterXid: cur.ThroughXid,
				UptoXid: upto, EventType: m.EventType, FilterSets: sets,
			})
		} else {
			err = q.RollupBatch(ctx, aggregatedb.RollupBatchParams{
				TenantID: tenantID, MeterID: m.ID, ValueProperty: m.ValueProperty, AfterXid: cur.ThroughXid,
				UptoXid: upto, EventType: m.EventType, FilterSets: sets,
			})
		}
		if err != nil {
			return fmt.Errorf("roll up %s: %w", m.Key, err)
		}
		if w.onBatch != nil {
			if err := w.onBatch(ctx, tx, Batch{
				TenantID: tenantID, Meter: m, At: f.At, AfterXID: cur.ThroughXid, UptoXID: upto,
			}); err != nil {
				return err
			}
		}
		if w.failAfterUpsert != nil {
			if err := w.failAfterUpsert(); err != nil {
				return err
			}
		}

		at := cur.ThroughAt
		if upto == safe {
			at, done = f.At, true
		}
		return q.AdvanceCursor(ctx, aggregatedb.AdvanceCursorParams{
			ThroughXid: upto, ThroughAt: at, TenantID: tenantID, MeterID: m.ID,
		})
	})
	return done, err
}
