package limit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/aggregate"
	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/limit"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/rating"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

var ctx = context.Background()

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func dp(s string) *decimal.Decimal {
	v := d(s)
	return &v
}

type env struct {
	pool   *pgxpool.Pool
	tenant uuid.UUID
	ingest *ingest.Service
	limits *limit.Service
	agg    *aggregate.Worker
	month  time.Time // start of the current month, by the database clock
	seq    int
}

// newEnv bills cus_1 this month on a plan with limits: tokens soft 1,000
// and hard 2,000; calls hard 5; peak soft 50. "users" has no limit.
func newEnv(t *testing.T) *env {
	t.Helper()
	pool := pgtest.NewDB(t)
	var now time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now))
	month := ingest.MonthOf(now)
	_, err := ingest.EnsurePartitions(ctx, pool, month.Add(-1), month.Add(1))
	require.NoError(t, err)
	tn, _, err := auth.NewService(pool).CreateTenant(ctx, "T", "USD")
	require.NoError(t, err)
	meters := meter.NewService(pool)
	for _, def := range []meter.Definition{
		{Key: "tokens", EventType: "llm.completion", Aggregation: meter.Sum, ValueProperty: "tokens"},
		{Key: "calls", EventType: "llm.completion", Aggregation: meter.Count},
		{Key: "peak", EventType: "llm.completion", Aggregation: meter.Max, ValueProperty: "tokens"},
		{Key: "users", EventType: "llm.completion", Aggregation: meter.UniqueCount, ValueProperty: "user"},
	} {
		_, err := meters.Create(ctx, tn.ID, def)
		require.NoError(t, err)
	}
	_, err = customer.NewService(pool).Create(ctx, tn.ID, "cus_1", "")
	require.NoError(t, err)
	plans := plan.NewService(pool)
	_, err = plans.CreatePlan(ctx, tn.ID, "pro", "Pro")
	require.NoError(t, err)
	_, err = plans.CreateVersion(ctx, tn.ID, "pro", plan.VersionInput{
		Components: []rating.Component{{Name: "Tokens", MeterKey: "tokens", Model: rating.PerUnit, UnitPrice: d("0.001")}},
		Limits: []plan.Limit{
			{MeterKey: "tokens", Soft: dp("1000"), Hard: dp("2000")},
			{MeterKey: "calls", Hard: dp("5")},
			{MeterKey: "peak", Soft: dp("50")},
		},
	})
	require.NoError(t, err)
	_, err = plans.Publish(ctx, tn.ID, "pro", 1)
	require.NoError(t, err)
	_, err = plans.Subscribe(ctx, tn.ID, plan.SubscribeInput{CustomerExternalID: "cus_1", PlanKey: "pro", Version: 1, StartsAt: month.Time()})
	require.NoError(t, err)

	return &env{
		pool: pool, tenant: tn.ID, ingest: ingest.NewService(pool, ingest.Options{}), limits: limit.NewService(pool),
		agg:   aggregate.NewWorker(pool, aggregate.Options{OnBatch: limit.Thresholds()}),
		month: month.Time(),
	}
}

func (e *env) send(t *testing.T, offset time.Duration, props ...string) {
	t.Helper()
	raw := make([]json.RawMessage, len(props))
	for i, p := range props {
		e.seq++
		raw[i] = json.RawMessage(fmt.Sprintf(
			`{"event_id":"ev%d","customer_id":"cus_1","event_type":"llm.completion","occurred_at":%q,"properties":%s}`,
			e.seq, e.month.Add(offset).Format(time.RFC3339Nano), p))
	}
	rs, err := e.ingest.Ingest(ctx, e.tenant, raw)
	require.NoError(t, err)
	for _, r := range rs {
		require.Equal(t, ingest.StatusAccepted, r.Status, r.Reason)
	}
}

func (e *env) entitlement(t *testing.T, meterKey string) limit.Entitlement {
	t.Helper()
	ent, err := e.limits.Entitlement(ctx, e.tenant, "cus_1", meterKey)
	require.NoError(t, err)
	return ent
}

// FR-LIM-01, FR-LIM-03: rollups plus the events the rollups have not seen.
func TestEntitlementCombinesRollupsAndRecentEvents(t *testing.T) {
	e := newEnv(t)
	e.send(t, time.Minute, `{"tokens":500}`)
	require.NoError(t, e.agg.RunOnce(ctx))
	e.send(t, 2*time.Minute, `{"tokens":700}`) // not rolled up yet

	ent := e.entitlement(t, "tokens")
	assert.True(t, d("1200").Equal(ent.Used), "500 from rollups + 700 recent, got %s", ent.Used)
	assert.True(t, ent.SoftReached)
	assert.False(t, ent.HardReached)
	require.NotNil(t, ent.Remaining)
	assert.True(t, d("800").Equal(*ent.Remaining))
	assert.True(t, e.month.Equal(ent.PeriodStart))

	require.NoError(t, e.agg.RunOnce(ctx))
	assert.True(t, d("1200").Equal(e.entitlement(t, "tokens").Used), "the same after the aggregator catches up: nothing counted twice")
}

func TestEntitlementCountAndMax(t *testing.T) {
	e := newEnv(t)
	e.send(t, time.Minute, `{"tokens":30}`, `{"tokens":80}`, `{"tokens":20}`)
	require.NoError(t, e.agg.RunOnce(ctx))
	e.send(t, 2*time.Minute, `{"tokens":40}`, `{"tokens":5}`, `{"tokens":1}`)

	calls := e.entitlement(t, "calls")
	assert.True(t, d("6").Equal(calls.Used))
	assert.True(t, calls.HardReached)
	assert.True(t, decimal.Zero.Equal(*calls.Remaining), "remaining never goes below zero")
	assert.Nil(t, calls.SoftLimit)

	peak := e.entitlement(t, "peak")
	assert.True(t, d("80").Equal(peak.Used))
	assert.True(t, peak.SoftReached)
	assert.Nil(t, peak.Remaining, "no hard limit, nothing remaining to report")
}

func TestEntitlementRejectsUniqueCount(t *testing.T) {
	e := newEnv(t)
	_, err := e.limits.Entitlement(ctx, e.tenant, "cus_1", "users")
	var vErr *validate.Error
	require.ErrorAs(t, err, &vErr)
	_, err = e.limits.Entitlement(ctx, e.tenant, "cus_1", "nope")
	require.ErrorIs(t, err, meter.ErrNotFound)
}

func (e *env) thresholdMessages(t *testing.T, meterKey string) []string {
	t.Helper()
	rows, err := e.pool.Query(ctx, `SELECT body FROM outbox_messages WHERE event_type = 'threshold.reached'
		AND body::jsonb -> 'data' ->> 'meter' = $1 ORDER BY created_at, id`, meterKey)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var body string
		require.NoError(t, rows.Scan(&body))
		out = append(out, body)
	}
	require.NoError(t, rows.Err())
	return out
}

// FR-WHK-01, FR-LIM-02: threshold.reached fires once per level per month.
func TestThresholdReachedOncePerLevel(t *testing.T) {
	e := newEnv(t)
	e.send(t, time.Minute, `{"tokens":600}`)
	require.NoError(t, e.agg.RunOnce(ctx))
	assert.Empty(t, e.thresholdMessages(t, "tokens"))

	e.send(t, 2*time.Minute, `{"tokens":500}`) // 1,100: soft
	require.NoError(t, e.agg.RunOnce(ctx))
	msgs := e.thresholdMessages(t, "tokens")
	require.Len(t, msgs, 1)
	assert.Contains(t, msgs[0], `"level":"soft"`)
	assert.Contains(t, msgs[0], `"meter":"tokens"`)
	assert.Contains(t, msgs[0], `"used":"1100"`)

	e.send(t, 3*time.Minute, `{"tokens":100}`)
	require.NoError(t, e.agg.RunOnce(ctx))
	assert.Len(t, e.thresholdMessages(t, "tokens"), 1, "soft fires once")

	e.send(t, 4*time.Minute, `{"tokens":1000}`) // 2,200: hard
	require.NoError(t, e.agg.RunOnce(ctx))
	msgs = e.thresholdMessages(t, "tokens")
	require.Len(t, msgs, 2)
	assert.Contains(t, msgs[1], `"level":"hard"`)

	peak := e.thresholdMessages(t, "peak")
	require.Len(t, peak, 1, "peak crossed its soft limit of 50 with the first event, once")
	assert.Contains(t, peak[0], `"level":"soft"`)
}

func TestUsageSeries(t *testing.T) {
	e := newEnv(t)
	e.send(t, time.Minute, `{"tokens":10,"user":"a"}`, `{"tokens":20,"user":"b"}`)
	e.send(t, time.Hour+time.Minute, `{"tokens":5,"user":"a"}`)
	e.send(t, 24*time.Hour+time.Minute, `{"tokens":1,"user":"c"}`)
	require.NoError(t, e.agg.RunOnce(ctx))
	to := e.month.Add(32 * 24 * time.Hour)

	hours, err := e.limits.Usage(ctx, e.tenant, "cus_1", "tokens", e.month, to, "hour")
	require.NoError(t, err)
	require.Len(t, hours, 3)
	assert.True(t, d("30").Equal(hours[0].Value))
	assert.Equal(t, int64(2), hours[0].Events)
	assert.True(t, e.month.Add(time.Hour).Equal(hours[1].Start))

	days, err := e.limits.Usage(ctx, e.tenant, "cus_1", "tokens", e.month, to, "day")
	require.NoError(t, err)
	require.Len(t, days, 2)
	assert.True(t, d("35").Equal(days[0].Value))

	users, err := e.limits.Usage(ctx, e.tenant, "cus_1", "users", e.month, to, "hour")
	require.NoError(t, err)
	assert.True(t, d("2").Equal(users[0].Value), "a and b")

	var vErr *validate.Error
	_, err = e.limits.Usage(ctx, e.tenant, "cus_1", "users", e.month, to, "day")
	require.ErrorAs(t, err, &vErr, "unique counts do not add across hours")
	_, err = e.limits.Usage(ctx, e.tenant, "cus_1", "tokens", e.month, to, "week")
	require.ErrorAs(t, err, &vErr)
}
