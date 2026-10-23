package aggregate_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/aggregate"
	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

// Aggregator and INV-3 tests (FR-AGG-01..05, INV-3). Written before the
// aggregator, as rule 15.1.3 asks for core rules.

func TestMain(m *testing.M) { pgtest.Main(m) }

var (
	ctx  = context.Background()
	sep  = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	oct  = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	far  = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	from = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
)

type env struct {
	pool    *pgxpool.Pool
	tenant  uuid.UUID
	ingest  *ingest.Service
	meters  *meter.Service
	checker *aggregate.Checker
	all     []meter.Meter
	seq     int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := pgtest.NewDB(t)
	_, err := ingest.EnsurePartitions(ctx, pool, mustMonth("2026-08"), mustMonth("2026-12"))
	require.NoError(t, err)
	tn, _, err := auth.NewService(pool).CreateTenant(ctx, "T", "USD")
	require.NoError(t, err)
	e := &env{pool: pool, tenant: tn.ID, ingest: ingest.NewService(pool, ingest.Options{}),
		meters: meter.NewService(pool), checker: aggregate.NewChecker(pool)}
	for _, d := range []meter.Definition{
		{Key: "calls", EventType: "llm.completion", Aggregation: meter.Count},
		{Key: "tokens", EventType: "llm.completion", Aggregation: meter.Sum, ValueProperty: "tokens"},
		{Key: "large", EventType: "llm.completion", Aggregation: meter.Sum, ValueProperty: "tokens", Filters: json.RawMessage(`{"model":"large"}`)},
		{Key: "peak", EventType: "llm.completion", Aggregation: meter.Max, ValueProperty: "tokens"},
		{Key: "users", EventType: "llm.completion", Aggregation: meter.UniqueCount, ValueProperty: "user"},
	} {
		m, err := e.meters.Create(ctx, tn.ID, d)
		require.NoError(t, err)
		e.all = append(e.all, m)
	}
	return e
}

func mustMonth(s string) ingest.Month {
	m, err := ingest.ParseMonth(s)
	if err != nil {
		panic(err)
	}
	return m
}

func (e *env) send(t *testing.T, customer string, at time.Time, props ...string) {
	t.Helper()
	raw := make([]json.RawMessage, len(props))
	for i, p := range props {
		e.seq++
		raw[i] = json.RawMessage(fmt.Sprintf(
			`{"event_id":"ev%d","customer_id":%q,"event_type":"llm.completion","occurred_at":%q,"properties":%s}`,
			e.seq, customer, at.Format(time.RFC3339Nano), p))
	}
	rs, err := e.ingest.Ingest(ctx, e.tenant, raw)
	require.NoError(t, err)
	for _, r := range rs {
		require.Equal(t, ingest.StatusAccepted, r.Status, r.Reason)
	}
}

// fixture sends events over several hours and two customers, with values
// that are missing, invalid, filtered out, and repeated.
func (e *env) fixture(t *testing.T) {
	t.Helper()
	for h := range 5 {
		at := sep.Add(time.Duration(h)*time.Hour + 10*time.Minute)
		e.send(t, "cus_1", at,
			`{"tokens":100,"model":"large","user":"u1"}`,
			`{"tokens":2.5,"model":"small","user":"u2"}`,
			`{"model":"large","user":"u1"}`,
			`{"tokens":"x","user":{"a":1}}`)
		e.send(t, "cus_2", at, fmt.Sprintf(`{"tokens":%d,"model":"large","user":"u%d"}`, 1000*(h+1), h))
	}
}

// check runs the INV-3 comparison over everything for both customers.
func (e *env) check(t *testing.T) error {
	t.Helper()
	for _, c := range []string{"cus_1", "cus_2"} {
		if err := e.checker.Check(ctx, e.tenant, c, e.all, from, far, far); err != nil {
			return err
		}
	}
	return nil
}

type rollup struct {
	events, values int64
	sum, max       string
	unique         int64
}

func (e *env) rollup(t *testing.T, meterKey, customer string, hour time.Time) rollup {
	t.Helper()
	var (
		r        rollup
		sum, max *decimal.Decimal
		unique   *int64
	)
	err := e.pool.QueryRow(ctx, `
		SELECT r.event_count, r.value_count, r.sum_value, r.max_value, r.unique_count
		FROM meter_rollups r JOIN meters m ON m.id = r.meter_id
		WHERE r.tenant_id = $1 AND m.key = $2 AND r.customer_external_id = $3 AND r.hour = $4`,
		e.tenant, meterKey, customer, hour).Scan(&r.events, &r.values, &sum, &max, &unique)
	require.NoError(t, err, "%s %s %s", meterKey, customer, hour)
	if sum != nil {
		r.sum = sum.String()
	}
	if max != nil {
		r.max = max.String()
	}
	if unique != nil {
		r.unique = *unique
	}
	return r
}

// FR-AGG-01, FR-AGG-05: hourly rollups per meter, customer, and hour hold
// exactly what the raw events say.
func TestRollupsMatchRawEvents(t *testing.T) {
	e := newEnv(t)
	e.fixture(t)
	w := aggregate.NewWorker(e.pool, aggregate.Options{BatchSize: 3})
	require.NoError(t, w.RunOnce(ctx))
	require.NoError(t, e.check(t))

	h2 := sep.Add(2 * time.Hour)
	assert.Equal(t, rollup{events: 4, values: 4}, e.rollup(t, "calls", "cus_1", h2))
	assert.Equal(t, rollup{events: 4, values: 2, sum: "102.5", max: "100"}, e.rollup(t, "tokens", "cus_1", h2))
	assert.Equal(t, rollup{events: 2, values: 1, sum: "100", max: "100"}, e.rollup(t, "large", "cus_1", h2), "filter applied")
	assert.Equal(t, rollup{events: 4, values: 3, unique: 2}, e.rollup(t, "users", "cus_1", h2), "u1, u2; the object is invalid")
	assert.Equal(t, rollup{events: 1, values: 1, sum: "3000", max: "3000"}, e.rollup(t, "tokens", "cus_2", h2))
}

// FR-AGG-03: a late event updates its original hour; unique counts are
// recounted, not added.
func TestLateEventUpdatesItsOriginalHour(t *testing.T) {
	e := newEnv(t)
	e.fixture(t)
	w := aggregate.NewWorker(e.pool, aggregate.Options{})
	require.NoError(t, w.RunOnce(ctx))

	h1 := sep.Add(time.Hour)
	e.send(t, "cus_1", h1.Add(30*time.Minute), `{"tokens":500,"model":"large","user":"u1"}`)
	require.NoError(t, w.RunOnce(ctx))
	require.NoError(t, e.check(t))

	assert.Equal(t, rollup{events: 5, values: 3, sum: "602.5", max: "500"}, e.rollup(t, "tokens", "cus_1", h1))
	assert.Equal(t, int64(2), e.rollup(t, "users", "cus_1", h1).unique, "u1 again is not a new user")
}

// Phase 4 acceptance (FR-AGG-02): a worker killed mid-run leaves no partial
// batch behind, and a restart gives correct rollups with no double count.
func TestCrashMidBatchThenRestart(t *testing.T) {
	e := newEnv(t)
	e.fixture(t)
	w := aggregate.NewWorker(e.pool, aggregate.Options{BatchSize: 2})

	batches := 0
	crash := errors.New("simulated crash")
	w.FailAfterUpsert(func() error {
		batches++
		if batches == 3 {
			return crash // rollups written, cursor not moved: the transaction rolls back
		}
		return nil
	})
	require.ErrorIs(t, w.RunOnce(ctx), crash)

	w.FailAfterUpsert(nil)
	require.NoError(t, w.RunOnce(ctx))
	require.NoError(t, e.check(t), "no batch lost, none counted twice")
	assert.Equal(t, int64(4), e.rollup(t, "calls", "cus_1", sep).events)
}

// FR-AGG-02: workers may run side by side.
func TestConcurrentWorkers(t *testing.T) {
	e := newEnv(t)
	e.fixture(t)
	var wg sync.WaitGroup
	for range 4 {
		w := aggregate.NewWorker(e.pool, aggregate.Options{BatchSize: 2})
		wg.Go(func() {
			for range 3 {
				assert.NoError(t, w.RunOnce(ctx))
			}
		})
	}
	wg.Wait()
	require.NoError(t, aggregate.NewWorker(e.pool, aggregate.Options{}).RunOnce(ctx))
	require.NoError(t, e.check(t))
	assert.Equal(t, int64(4), e.rollup(t, "calls", "cus_1", sep).events)
}

// R-1, ADR-0008: an ingest transaction still open when the aggregator runs
// is not skipped, even though a newer transaction committed before it.
func TestInFlightTransactionIsNotSkipped(t *testing.T) {
	e := newEnv(t)
	w := aggregate.NewWorker(e.pool, aggregate.Options{})

	slow, err := e.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = slow.Rollback(ctx) }()
	_, err = slow.Exec(ctx, `
		INSERT INTO events (id, tenant_id, event_id, customer_external_id, event_type, occurred_at, properties, payload_hash)
		VALUES (gen_random_uuid(), $1, 'slow', 'cus_1', 'llm.completion', $2, '{"tokens":7}', '\x00')`, e.tenant, sep)
	require.NoError(t, err)

	e.send(t, "cus_1", sep, `{"tokens":1}`) // newer transaction, commits first
	require.NoError(t, w.RunOnce(ctx))
	var rows int
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT count(*) FROM meter_rollups WHERE tenant_id = $1`, e.tenant).Scan(&rows))
	assert.Zero(t, rows, "the open transaction holds the safe point back: nothing is rolled up yet")

	require.NoError(t, slow.Commit(ctx))
	require.NoError(t, w.RunOnce(ctx))
	assert.Equal(t, rollup{events: 2, values: 2, sum: "8", max: "7"}, e.rollup(t, "tokens", "cus_1", sep), "both events, once each")
	require.NoError(t, e.check(t))
}

// ADR-0008: an open transaction holds every meter's rollups back, so the
// worker warns about it, by pid and age, never with its query, and at most
// once a minute.
func TestHeldBackWorkerWarns(t *testing.T) {
	e := newEnv(t)
	var logs bytes.Buffer
	w := aggregate.NewWorker(e.pool, aggregate.Options{
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)), HeldBackWarning: time.Millisecond,
	})

	require.NoError(t, w.RunOnce(ctx))
	assert.NotContains(t, logs.String(), "held back", "no open transaction, no warning")

	slow, err := e.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = slow.Rollback(ctx) }()
	// Taking a transaction ID is what any write does first.
	_, err = slow.Exec(ctx, `SELECT pg_current_xact_id() /* secret-query-text */`)
	require.NoError(t, err)
	time.Sleep(5 * time.Millisecond)

	require.NoError(t, w.RunOnce(ctx))
	out := logs.String()
	assert.Contains(t, out, `"msg":"aggregator held back by an open transaction"`)
	assert.Contains(t, out, `"pid":`)
	assert.NotContains(t, out, "secret-query-text")

	logs.Reset()
	require.NoError(t, w.RunOnce(ctx))
	assert.NotContains(t, logs.String(), "held back", "at most once a minute")
}

// A meter created after events were rolled up backfills them.
func TestNewMeterBackfills(t *testing.T) {
	e := newEnv(t)
	e.fixture(t)
	w := aggregate.NewWorker(e.pool, aggregate.Options{})
	require.NoError(t, w.RunOnce(ctx))

	late, err := e.meters.Create(ctx, e.tenant, meter.Definition{Key: "small", EventType: "llm.completion", Aggregation: meter.Count, Filters: json.RawMessage(`{"model":"small"}`)})
	require.NoError(t, err)
	e.all = append(e.all, late)
	require.NoError(t, w.RunOnce(ctx))
	require.NoError(t, e.check(t))
	assert.Equal(t, int64(1), e.rollup(t, "small", "cus_1", sep).events)
}

// Phase 4 acceptance (INV-3a): with the aggregator stopped, the check says
// "behind": retryable, not an alert.
func TestCheckWhenAggregatorIsBehind(t *testing.T) {
	e := newEnv(t)
	e.fixture(t)
	err := e.checker.Check(ctx, e.tenant, "cus_1", e.all, sep, oct, far)
	require.ErrorIs(t, err, aggregate.ErrRollupsBehind)
	assert.NotErrorIs(t, err, aggregate.ErrMismatch)

	// Events ingested after the invoice's cutoff do not make it "behind".
	require.NoError(t, aggregate.NewWorker(e.pool, aggregate.Options{}).RunOnce(ctx))
	var cutoff time.Time
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&cutoff))
	e.send(t, "cus_1", sep, `{"tokens":1}`)
	require.NoError(t, e.checker.Check(ctx, e.tenant, "cus_1", e.all, sep, oct, cutoff))
}

// Phase 4 acceptance (INV-3b): a corrupted rollup is caught.
func TestCheckDetectsCorruptRollup(t *testing.T) {
	e := newEnv(t)
	e.fixture(t)
	require.NoError(t, aggregate.NewWorker(e.pool, aggregate.Options{}).RunOnce(ctx))
	require.NoError(t, e.check(t))

	for name, stmt := range map[string]string{
		"sum":   `UPDATE meter_rollups SET sum_value = sum_value + 1 WHERE sum_value IS NOT NULL AND customer_external_id = 'cus_2'`,
		"count": `UPDATE meter_rollups SET event_count = event_count + 1 WHERE customer_external_id = 'cus_2'`,
		"lost":  `DELETE FROM meter_rollups WHERE customer_external_id = 'cus_2' AND hour = '2026-09-01 03:00:00+00'`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := e.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, stmt)
			require.NoError(t, err)
			// Commit the corruption, check, then put the rollups back by
			// rebuilding: easier to keep each case independent.
			require.NoError(t, tx.Commit(ctx))
			err = e.checker.Check(ctx, e.tenant, "cus_2", e.all, from, far, far)
			require.ErrorIs(t, err, aggregate.ErrMismatch)
			assert.NotErrorIs(t, err, aggregate.ErrRollupsBehind)

			_, err = e.pool.Exec(ctx, `DELETE FROM meter_rollups WHERE tenant_id = $1`, e.tenant)
			require.NoError(t, err)
			_, err = e.pool.Exec(ctx, `UPDATE aggregator_cursors SET through_xid = 0 WHERE tenant_id = $1`, e.tenant)
			require.NoError(t, err)
			require.NoError(t, aggregate.NewWorker(e.pool, aggregate.Options{}).RunOnce(ctx))
			require.NoError(t, e.check(t), "a rebuild from raw events repairs the rollups")
		})
	}
}
