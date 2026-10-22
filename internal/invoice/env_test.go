package invoice_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/aggregate"
	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/rating"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

var (
	ctx = context.Background()
	// September 2026: its watermark (Oct 2 + grace) is long past, so it can
	// be finalized with the real clock.
	sep     = mustMonth("2026-09")
	sepFrom = sep.Time()
	sepTo   = sep.Add(1).Time()
)

func mustMonth(s string) ingest.Month {
	m, err := ingest.ParseMonth(s)
	if err != nil {
		panic(err)
	}
	return m
}

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func dp(s string) *decimal.Decimal {
	v := d(s)
	return &v
}

type env struct {
	pool     *pgxpool.Pool
	agg      *aggregate.Worker
	invoices *invoice.Service
	ingest   *ingest.Service
	plans    *plan.Service
	meters   *meter.Service
	tenant   uuid.UUID
	seq      int
}

// newEnv creates a tenant with meters, customer cus_1, and the worked
// example plan "pro" (flat 49 + graduated tokens + per-unit calls, commit
// 100) subscribed from September 1, 2026.
func newEnv(t *testing.T, opts invoice.Options) *env {
	t.Helper()
	pool := pgtest.NewDB(t)
	// Tests ingest and then bill at once; the production 5 s settle delay
	// (TL-4) would leave those fresh events out of a default cutoff.
	if opts.SettleDelay == 0 {
		opts.SettleDelay = time.Microsecond
	}
	_, err := ingest.EnsurePartitions(ctx, pool, mustMonth("2026-08"), mustMonth("2026-12"))
	require.NoError(t, err)
	e := &env{
		pool:     pool,
		agg:      aggregate.NewWorker(pool, aggregate.Options{}),
		invoices: invoice.NewService(pool, opts),
		// Events in these tests are in the past; the future limit is moot.
		ingest: ingest.NewService(pool, ingest.Options{}),
		plans:  plan.NewService(pool),
		meters: meter.NewService(pool),
	}
	e.tenant = e.newTenant(t, "USD")
	return e
}

func (e *env) newTenant(t *testing.T, currency string) uuid.UUID {
	t.Helper()
	tn, _, err := auth.NewService(e.pool).CreateTenant(ctx, "T", currency)
	require.NoError(t, err)
	for _, d := range []meter.Definition{
		{Key: "tokens", EventType: "llm.completion", Aggregation: meter.Sum, ValueProperty: "tokens"},
		{Key: "calls", EventType: "llm.completion", Aggregation: meter.Count},
		{Key: "peak", EventType: "llm.completion", Aggregation: meter.Max, ValueProperty: "tokens"},
		{Key: "users", EventType: "llm.completion", Aggregation: meter.UniqueCount, ValueProperty: "user"},
	} {
		_, err := e.meters.Create(ctx, tn.ID, d)
		require.NoError(t, err)
	}
	_, err = customer.NewService(e.pool).Create(ctx, tn.ID, "cus_1", "Acme")
	require.NoError(t, err)

	_, err = e.plans.CreatePlan(ctx, tn.ID, "pro", "Pro")
	require.NoError(t, err)
	_, err = e.plans.CreateVersion(ctx, tn.ID, "pro", plan.VersionInput{
		MinimumCommit: dp("100"),
		Components: []rating.Component{
			{Name: "Platform fee", Model: rating.Flat, Amount: d("49")},
			{Name: "Tokens", MeterKey: "tokens", Model: rating.Graduated, Included: d("1000000"), Tiers: []rating.Tier{
				{UpTo: dp("5000000"), UnitPrice: d("0.0020")},
				{UpTo: dp("20000000"), UnitPrice: d("0.0015")},
				{UnitPrice: d("0.0010")},
			}},
			{Name: "Calls", MeterKey: "calls", Model: rating.PerUnit, UnitPrice: d("0.01")},
		},
	})
	require.NoError(t, err)
	_, err = e.plans.Publish(ctx, tn.ID, "pro", 1)
	require.NoError(t, err)
	_, err = e.plans.Subscribe(ctx, tn.ID, plan.SubscribeInput{CustomerExternalID: "cus_1", PlanKey: "pro", Version: 1, StartsAt: sepFrom})
	require.NoError(t, err)
	return tn.ID
}

// send ingests events for cus_1 and requires them all accepted.
func (e *env) send(t *testing.T, at time.Time, props ...string) {
	t.Helper()
	raw := make([]json.RawMessage, len(props))
	for i, p := range props {
		e.seq++
		raw[i] = json.RawMessage(fmt.Sprintf(
			`{"event_id":"ev%d","customer_id":"cus_1","event_type":"llm.completion","occurred_at":%q,"properties":%s}`,
			e.seq, at.Format(time.RFC3339Nano), p))
	}
	rs, err := e.ingest.Ingest(ctx, e.tenant, raw)
	require.NoError(t, err)
	for _, r := range rs {
		require.Equal(t, ingest.StatusAccepted, r.Status, r.Reason)
	}
}

// dbNow is the database clock, the one ingested_at comes from.
func (e *env) dbNow(t *testing.T) time.Time {
	t.Helper()
	var now time.Time
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now))
	return now
}

// usage sends a typical month of usage: 9M tokens over 3 calls.
func (e *env) usage(t *testing.T) {
	t.Helper()
	at := sepFrom.Add(36 * time.Hour)
	e.send(t, at,
		`{"tokens":4000000,"user":"u1"}`,
		`{"tokens":3000000,"user":"u2"}`,
		`{"tokens":2000000,"user":"u1"}`)
}

func (e *env) draft(t *testing.T, cutoff *time.Time) invoice.Invoice {
	t.Helper()
	inv, err := e.invoices.Draft(ctx, e.tenant, "cus_1", sep, cutoff)
	require.NoError(t, err)
	return inv
}

// rollUp runs one aggregator pass, as the worker would before a finalize:
// finalize refuses while rollups are behind the invoice (INV-3a).
func (e *env) rollUp(t *testing.T) {
	t.Helper()
	require.NoError(t, e.agg.RunOnce(ctx))
}
