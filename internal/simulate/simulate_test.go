package simulate_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/rating"
	"github.com/untamedbilal/metra/internal/simulate"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

var (
	ctx = context.Background()
	// September 2026 can be finalized with the real clock; October can be
	// with the test clock below.
	sep = mustMonth("2026-09")
	oct = mustMonth("2026-10")
	// A clock past October's watermark, for finalizing October invoices.
	afterOctober = time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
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

// Hand-rated September totals, in minor units (section 8).
//
// pro v1: flat 49, tokens graduated (1M free; 0.0020 to 5M, 0.0015 to 20M,
// then 0.0010), calls 0.01 each, minimum commit 100.
// pro v2 (the draft candidate): flat 59, tokens volume with the same tiers,
// calls 0.02 each, no commit.
const (
	// cus_1, 9M tokens over 3 calls. v1: 4,900 + 1,450,000 (8.3) + 3.
	cus1Current = 1_454_903
	// v2: 5,900 + 1,200,000 (8.4) + 6.
	cus1Candidate = 1_205_906
	// cus_2, 1M tokens (all free) over 2 calls. v1: 4,900 + 0 + 2, plus a
	// top-up of 10,000 - 2 = 9,998.
	cus2Current = 14_900
	// v2: 5,900 + 0 + 4.
	cus2Candidate = 5_904
	// cus_3, no usage, on basic v1 (flat 10) for Sept 1-16 and pro v1 from
	// Sept 16: 500 + 2,450 + a top-up of the prorated commit, 5,000.
	cus3Current = 7_950
	// v2 replaces both versions: 59 prorated over two 15-day parts.
	cus3Candidate = 2_950 + 2_950
)

type env struct {
	pool     *pgxpool.Pool
	agg      *aggregate.Worker
	invoices *invoice.Service
	sims     *simulate.Service
	ingest   *ingest.Service
	plans    *plan.Service
	tenant   uuid.UUID
	seq      int
}

// newEnv creates a tenant with meters tokens and calls; plans pro (v1
// published, v2 draft) and basic (v1 published); customers cus_1 and
// cus_2 on pro v1 from September 1, cus_3 on basic v1 then pro v1 from
// September 16, and cus_4 with no subscription; and the usage above.
func newEnv(t *testing.T, opts simulate.Options) *env {
	t.Helper()
	pool := pgtest.NewDB(t)
	_, err := ingest.EnsurePartitions(ctx, pool, mustMonth("2026-08"), mustMonth("2026-12"))
	require.NoError(t, err)
	// Tests ingest and then price at once; the production 5 s settle delay
	// (TL-4) would leave fresh events out.
	settle := time.Microsecond
	invoices := invoice.NewService(pool, invoice.Options{SettleDelay: settle, Now: func() time.Time { return afterOctober }})
	if opts.SettleDelay == 0 {
		opts.SettleDelay = settle
	}
	e := &env{
		pool:     pool,
		agg:      aggregate.NewWorker(pool, aggregate.Options{}),
		invoices: invoices,
		sims:     simulate.NewService(pool, invoices, opts),
		ingest:   ingest.NewService(pool, ingest.Options{}),
		plans:    plan.NewService(pool),
	}
	tn, _, err := auth.NewService(pool).CreateTenant(ctx, "T", "USD")
	require.NoError(t, err)
	e.tenant = tn.ID

	meters := meter.NewService(pool)
	for _, def := range []meter.Definition{
		{Key: "tokens", EventType: "llm.completion", Aggregation: meter.Sum, ValueProperty: "tokens"},
		{Key: "calls", EventType: "llm.completion", Aggregation: meter.Count},
	} {
		_, err := meters.Create(ctx, e.tenant, def)
		require.NoError(t, err)
	}
	for _, id := range []string{"cus_1", "cus_2", "cus_3", "cus_4"} {
		_, err := customer.NewService(pool).Create(ctx, e.tenant, id, id)
		require.NoError(t, err)
	}

	tiers := []rating.Tier{
		{UpTo: dp("5000000"), UnitPrice: d("0.0020")},
		{UpTo: dp("20000000"), UnitPrice: d("0.0015")},
		{UnitPrice: d("0.0010")},
	}
	e.version(t, "pro", plan.VersionInput{
		MinimumCommit: dp("100"),
		Components: []rating.Component{
			{Name: "Platform fee", Model: rating.Flat, Amount: d("49")},
			{Name: "Tokens", MeterKey: "tokens", Model: rating.Graduated, Included: d("1000000"), Tiers: tiers},
			{Name: "Calls", MeterKey: "calls", Model: rating.PerUnit, UnitPrice: d("0.01")},
		},
	}, true)
	e.version(t, "pro", plan.VersionInput{
		Components: []rating.Component{
			{Name: "Platform fee", Model: rating.Flat, Amount: d("59")},
			{Name: "Tokens", MeterKey: "tokens", Model: rating.Volume, Included: d("1000000"), Tiers: tiers},
			{Name: "Calls", MeterKey: "calls", Model: rating.PerUnit, UnitPrice: d("0.02")},
		},
	}, false)
	e.version(t, "basic", plan.VersionInput{
		Components: []rating.Component{{Name: "Base fee", Model: rating.Flat, Amount: d("10")}},
	}, true)

	sepFrom := sep.Time()
	mid := sepFrom.Add(15 * 24 * time.Hour)
	for _, s := range []plan.SubscribeInput{
		{CustomerExternalID: "cus_1", PlanKey: "pro", Version: 1, StartsAt: sepFrom},
		{CustomerExternalID: "cus_2", PlanKey: "pro", Version: 1, StartsAt: sepFrom},
		{CustomerExternalID: "cus_3", PlanKey: "basic", Version: 1, StartsAt: sepFrom, EndsAt: &mid},
		{CustomerExternalID: "cus_3", PlanKey: "pro", Version: 1, StartsAt: mid},
	} {
		_, err := e.plans.Subscribe(ctx, e.tenant, s)
		require.NoError(t, err)
	}

	at := sepFrom.Add(36 * time.Hour)
	e.send(t, "cus_1", at, `{"tokens":4000000}`, `{"tokens":3000000}`, `{"tokens":2000000}`)
	e.send(t, "cus_2", at, `{"tokens":600000}`, `{"tokens":400000}`)
	return e
}

func (e *env) version(t *testing.T, planKey string, in plan.VersionInput, publish bool) plan.Version {
	t.Helper()
	if _, err := e.plans.GetPlan(ctx, e.tenant, planKey); errors.Is(err, plan.ErrNotFound) {
		_, err := e.plans.CreatePlan(ctx, e.tenant, planKey, planKey)
		require.NoError(t, err)
	}
	v, err := e.plans.CreateVersion(ctx, e.tenant, planKey, in)
	require.NoError(t, err)
	if publish {
		v, err = e.plans.Publish(ctx, e.tenant, planKey, v.Version)
		require.NoError(t, err)
	}
	return v
}

// send ingests events and requires them all accepted.
func (e *env) send(t *testing.T, customerID string, at time.Time, props ...string) {
	t.Helper()
	raw := make([]json.RawMessage, len(props))
	for i, p := range props {
		e.seq++
		raw[i] = json.RawMessage(fmt.Sprintf(
			`{"event_id":"ev%d","customer_id":%q,"event_type":"llm.completion","occurred_at":%q,"properties":%s}`,
			e.seq, customerID, at.Format(time.RFC3339Nano), p))
	}
	rs, err := e.ingest.Ingest(ctx, e.tenant, raw)
	require.NoError(t, err)
	for _, r := range rs {
		require.Equal(t, ingest.StatusAccepted, r.Status, r.Reason)
	}
}

// finalize drafts and finalizes a customer's period, after the aggregator
// has caught up (INV-3a).
func (e *env) finalize(t *testing.T, customerID string, period ingest.Month) invoice.Invoice {
	t.Helper()
	require.NoError(t, e.agg.RunOnce(ctx))
	dr, err := e.invoices.Draft(ctx, e.tenant, customerID, period, nil)
	require.NoError(t, err)
	inv, err := e.invoices.Finalize(ctx, e.tenant, dr.ID, "")
	require.NoError(t, err)
	return inv
}

// run creates a simulation, lets one runner pass complete it, and returns
// it with its results by customer.
func (e *env) run(t *testing.T, req simulate.Request) (simulate.Simulation, map[string]simulate.Result) {
	t.Helper()
	sim, err := e.sims.Create(ctx, e.tenant, req)
	require.NoError(t, err)
	require.Equal(t, simulate.StatusQueued, sim.Status)
	ran, err := e.sims.RunOnce(ctx)
	require.NoError(t, err)
	require.True(t, ran)
	return e.get(t, sim.ID)
}

func (e *env) get(t *testing.T, id uuid.UUID) (simulate.Simulation, map[string]simulate.Result) {
	t.Helper()
	sim, err := e.sims.Get(ctx, e.tenant, id)
	require.NoError(t, err)
	results := map[string]simulate.Result{}
	cursor := ""
	for {
		page, next, err := e.sims.Results(ctx, e.tenant, id, cursor, 2)
		require.NoError(t, err)
		for _, r := range page {
			results[r.CustomerID] = r
		}
		if next == "" {
			return sim, results
		}
		cursor = next
	}
}

// snapshot fingerprints every row of the billing tables, with the row's
// xmin, so even an update that writes the same values shows.
func (e *env) snapshot(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, table := range []string{
		"invoices", "invoice_lines", "invoice_voids", "live_invoices", "late_periods",
		"threshold_alerts", "outbox_messages", "webhook_deliveries", "meter_rollups",
		"aggregator_cursors", "events", "event_keys", "subscriptions", "plan_versions",
	} {
		var sum string
		err := e.pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT count(*) || ':' || coalesce(md5(string_agg(t.xmin::text || ':' || t::text, '|' ORDER BY t::text)), '') FROM %s t`,
			table)).Scan(&sum)
		require.NoError(t, err, table)
		out[table] = sum
	}
	return out
}

// FR-SIM-02, Phase 5 acceptance: the simulator changes no rows in invoice
// tables.
func TestSimulationWritesNothingToInvoiceTables(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	e.finalize(t, "cus_1", sep)
	// A late September event, adjusted on cus_1's October invoice.
	e.send(t, "cus_1", sep.Time().Add(48*time.Hour), `{"tokens":1000000}`)
	e.send(t, "cus_1", oct.Time().Add(9*24*time.Hour), `{"tokens":2000000}`)
	_, err := e.invoices.Draft(ctx, e.tenant, "cus_1", oct, nil)
	require.NoError(t, err)
	_, err = e.invoices.Draft(ctx, e.tenant, "cus_2", sep, nil)
	require.NoError(t, err)
	require.NoError(t, e.agg.RunOnce(ctx))

	before := e.snapshot(t)
	for _, req := range []simulate.Request{
		{Period: sep, PlanKey: "pro", Version: 2},
		{Period: oct, PlanKey: "pro", Version: 2},
		{Period: sep, PlanKey: "pro", Version: 1, CustomerIDs: []string{"cus_1", "cus_4"}},
	} {
		sim, _ := e.run(t, req)
		require.Equal(t, simulate.StatusSucceeded, sim.Status, sim.ErrorCode)
	}
	assert.Equal(t, before, e.snapshot(t))
}

// Phase 5 acceptance: simulating the current plan version reproduces the
// current totals exactly, whether a customer's period is finalized (what
// was billed) or not (a draft at the same cutoff).
func TestCurrentVersionReproducesCurrentTotals(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	sepInv := e.finalize(t, "cus_1", sep)
	require.EqualValues(t, cus1Current, sepInv.TotalMinor)

	sim, results := e.run(t, simulate.Request{Period: sep, PlanKey: "pro", Version: 1, CustomerIDs: []string{"cus_1", "cus_2"}})
	require.Equal(t, simulate.StatusSucceeded, sim.Status, sim.ErrorCode)
	require.Len(t, results, 2)

	r1 := results["cus_1"]
	assert.Equal(t, simulate.BasisFinalized, r1.Basis)
	assert.Equal(t, &sepInv.ID, r1.InvoiceID)
	assert.True(t, sepInv.CutoffAt.Equal(r1.CutoffAt))
	assert.EqualValues(t, sepInv.TotalMinor, r1.CurrentTotalMinor)
	assert.EqualValues(t, sepInv.TotalMinor, r1.SimulatedTotalMinor)
	assert.Zero(t, r1.DiffMinor)

	r2 := results["cus_2"]
	assert.Equal(t, simulate.BasisDraft, r2.Basis)
	assert.Nil(t, r2.InvoiceID)
	require.NotNil(t, sim.CutoffAt)
	assert.True(t, sim.CutoffAt.Equal(r2.CutoffAt))
	draft, err := e.invoices.Draft(ctx, e.tenant, "cus_2", sep, sim.CutoffAt)
	require.NoError(t, err)
	assert.EqualValues(t, cus2Current, draft.TotalMinor)
	assert.Equal(t, draft.TotalMinor, r2.CurrentTotalMinor)
	assert.Equal(t, draft.TotalMinor, r2.SimulatedTotalMinor)
	assert.Zero(t, r2.DiffMinor)

	assert.EqualValues(t, cus1Current+cus2Current, sim.CurrentTotalMinor)
	assert.Equal(t, sim.CurrentTotalMinor, sim.SimulatedTotalMinor)
	assert.Zero(t, sim.ChangeMinor)
}

// The current total is the period's own charges: adjustment lines bill
// earlier periods under their own versions (TL-1) and are left out, for a
// finalized invoice and for a draft alike.
func TestCurrentTotalsLeaveOutAdjustments(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	e.finalize(t, "cus_1", sep)
	e.send(t, "cus_1", sep.Time().Add(48*time.Hour), `{"tokens":1000000}`) // late: +1M tokens, +1 call
	e.send(t, "cus_1", oct.Time().Add(9*24*time.Hour), `{"tokens":2000000}`)
	// October for cus_1: 4,900 + 1M billable tokens at 0.0020 (200,000) + 1
	// call; the adjustment adds 1M tokens in tier 2 (150,000) and a call.
	const octOwn, octAdjust = 4_900 + 200_000 + 1, 150_000 + 1

	octInv := e.finalize(t, "cus_1", oct)
	require.EqualValues(t, octOwn+octAdjust, octInv.TotalMinor)

	_, results := e.run(t, simulate.Request{Period: oct, PlanKey: "pro", Version: 1, CustomerIDs: []string{"cus_1"}})
	r := results["cus_1"]
	assert.Equal(t, simulate.BasisFinalized, r.Basis)
	assert.EqualValues(t, octOwn, r.CurrentTotalMinor)
	assert.EqualValues(t, octOwn, r.SimulatedTotalMinor)

	// The same October as a draft: void the invoice, keep the late marks.
	_, err := e.invoices.Void(ctx, e.tenant, octInv.ID, "re-run as a draft")
	require.NoError(t, err)
	sim, results := e.run(t, simulate.Request{Period: oct, PlanKey: "pro", Version: 1, CustomerIDs: []string{"cus_1"}})
	r = results["cus_1"]
	assert.Equal(t, simulate.BasisDraft, r.Basis)
	draft, err := e.invoices.Draft(ctx, e.tenant, "cus_1", oct, sim.CutoffAt)
	require.NoError(t, err)
	require.EqualValues(t, octOwn+octAdjust, draft.TotalMinor)
	assert.EqualValues(t, octOwn, r.CurrentTotalMinor)
	assert.EqualValues(t, octOwn, r.SimulatedTotalMinor)
}

// FR-SIM-01..03: the candidate replaces every part's version, with the
// parts' bounds kept (flat fees prorate the same), and the totals and
// differences are as rated by hand.
func TestCandidateTotals(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	e.finalize(t, "cus_1", sep)

	sim, results := e.run(t, simulate.Request{Period: sep, PlanKey: "pro", Version: 2})
	require.Equal(t, simulate.StatusSucceeded, sim.Status, sim.ErrorCode)
	assert.Equal(t, "pro", sim.PlanKey)
	assert.Equal(t, 2, sim.Version)
	assert.Nil(t, sim.CustomerIDs, "all customers")

	want := map[string][2]int64{
		"cus_1": {cus1Current, cus1Candidate},
		"cus_2": {cus2Current, cus2Candidate},
		"cus_3": {cus3Current, cus3Candidate},
	}
	require.Len(t, results, len(want), "cus_4 has no subscription and is not part of all")
	var current, simulated int64
	for id, w := range want {
		r := results[id]
		assert.Equal(t, w[0], r.CurrentTotalMinor, id)
		assert.Equal(t, w[1], r.SimulatedTotalMinor, id)
		assert.Equal(t, w[1]-w[0], r.DiffMinor, id)
		current += w[0]
		simulated += w[1]
	}
	assert.Equal(t, simulate.BasisFinalized, results["cus_1"].Basis)
	assert.Equal(t, simulate.BasisDraft, results["cus_2"].Basis)
	assert.Equal(t, 3, sim.Customers)
	assert.Zero(t, sim.Skipped)
	assert.Equal(t, current, sim.CurrentTotalMinor)
	assert.Equal(t, simulated, sim.SimulatedTotalMinor)
	assert.Equal(t, simulated-current, sim.ChangeMinor, "total revenue change")
}

// A finalized period is simulated at its invoice's cutoff: events ingested
// later are billed as adjustments on the next invoice, not in this period.
func TestFinalizedBasisUsesTheInvoiceCutoff(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	inv := e.finalize(t, "cus_1", sep)
	e.send(t, "cus_1", sep.Time().Add(48*time.Hour), `{"tokens":5000000}`)

	_, results := e.run(t, simulate.Request{Period: sep, PlanKey: "pro", Version: 2, CustomerIDs: []string{"cus_1"}})
	r := results["cus_1"]
	assert.True(t, inv.CutoffAt.Equal(r.CutoffAt))
	assert.EqualValues(t, cus1Current, r.CurrentTotalMinor)
	assert.EqualValues(t, cus1Candidate, r.SimulatedTotalMinor)
}

// FR-SIM-01: "all" means the customers subscribed in the period; a listed
// customer without a subscription is skipped and counted.
func TestScope(t *testing.T) {
	e := newEnv(t, simulate.Options{})

	sim, results := e.run(t, simulate.Request{Period: sep, PlanKey: "pro", Version: 2, CustomerIDs: []string{"cus_4", "cus_2", "cus_2"}})
	assert.Equal(t, []string{"cus_2", "cus_4"}, sim.CustomerIDs, "sorted, without duplicates")
	assert.Equal(t, 1, sim.Customers)
	assert.Equal(t, 1, sim.Skipped)
	require.Len(t, results, 1)
	assert.EqualValues(t, cus2Candidate-cus2Current, results["cus_2"].DiffMinor)

	// A period nobody is subscribed in succeeds with no results.
	sim, results = e.run(t, simulate.Request{Period: mustMonth("2026-08"), PlanKey: "pro", Version: 2})
	assert.Equal(t, simulate.StatusSucceeded, sim.Status)
	assert.Zero(t, sim.Customers)
	assert.Empty(t, results)
}

func TestCreateValidates(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	many := make([]string, simulate.MaxCustomers+1)
	for i := range many {
		many[i] = fmt.Sprintf("c%d", i)
	}
	for name, req := range map[string]simulate.Request{
		"unknown customer":  {Period: sep, PlanKey: "pro", Version: 2, CustomerIDs: []string{"cus_1", "cus_nobody"}},
		"empty list":        {Period: sep, PlanKey: "pro", Version: 2, CustomerIDs: []string{}},
		"too many":          {Period: sep, PlanKey: "pro", Version: 2, CustomerIDs: many},
		"future period":     {Period: mustMonth("2027-01"), PlanKey: "pro", Version: 2},
		"no plan key":       {Period: sep, Version: 2},
		"bad version":       {Period: sep, PlanKey: "pro", Version: 0},
		"blank customer ID": {Period: sep, PlanKey: "pro", Version: 2, CustomerIDs: []string{""}},
	} {
		_, err := e.sims.Create(ctx, e.tenant, req)
		var verr *validate.Error
		assert.ErrorAs(t, err, &verr, name)
	}

	_, err := e.sims.Create(ctx, e.tenant, simulate.Request{Period: sep, PlanKey: "pro", Version: 9})
	assert.ErrorIs(t, err, plan.ErrNotFound)
	_, err = e.sims.Create(ctx, e.tenant, simulate.Request{Period: sep, PlanKey: "enterprise", Version: 1})
	assert.ErrorIs(t, err, plan.ErrNotFound)
}

// FR-AUTH-04: a tenant cannot simulate with, read, or list another
// tenant's simulations or plan versions.
func TestTenantIsolation(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	sim, _ := e.run(t, simulate.Request{Period: sep, PlanKey: "pro", Version: 2})

	other, _, err := auth.NewService(e.pool).CreateTenant(ctx, "Other", "USD")
	require.NoError(t, err)
	_, err = e.sims.Get(ctx, other.ID, sim.ID)
	assert.ErrorIs(t, err, simulate.ErrNotFound)
	_, _, err = e.sims.Results(ctx, other.ID, sim.ID, "", 10)
	assert.ErrorIs(t, err, simulate.ErrNotFound)
	list, _, err := e.sims.List(ctx, other.ID, "", 10)
	require.NoError(t, err)
	assert.Empty(t, list)
	_, err = e.sims.Create(ctx, other.ID, simulate.Request{Period: sep, PlanKey: "pro", Version: 2})
	assert.ErrorIs(t, err, plan.ErrNotFound)
}

func TestListIsNewestFirstAndPaged(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	var ids []uuid.UUID
	for range 3 {
		sim, err := e.sims.Create(ctx, e.tenant, simulate.Request{Period: sep, PlanKey: "pro", Version: 2})
		require.NoError(t, err)
		ids = append(ids, sim.ID)
	}
	page, next, err := e.sims.List(ctx, e.tenant, "", 2)
	require.NoError(t, err)
	require.Len(t, page, 2)
	require.NotEmpty(t, next)
	rest, next, err := e.sims.List(ctx, e.tenant, next, 2)
	require.NoError(t, err)
	assert.Empty(t, next)
	require.Len(t, rest, 1)
	assert.Equal(t, []uuid.UUID{ids[2], ids[1], ids[0]}, []uuid.UUID{page[0].ID, page[1].ID, rest[0].ID})

	_, _, err = e.sims.List(ctx, e.tenant, "not a cursor", 2)
	var verr *validate.Error
	assert.ErrorAs(t, err, &verr)
}

// Two runners never take the same simulation (SKIP LOCKED).
func TestRunnersDoNotShareASimulation(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	sim, err := e.sims.Create(ctx, e.tenant, simulate.Request{Period: sep, PlanKey: "pro", Version: 2})
	require.NoError(t, err)

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		took int
	)
	for range 4 {
		wg.Go(func() {
			ran, err := e.sims.RunOnce(ctx)
			assert.NoError(t, err)
			if ran {
				mu.Lock()
				took++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	assert.Equal(t, 1, took)
	got, _ := e.get(t, sim.ID)
	assert.Equal(t, simulate.StatusSucceeded, got.Status)
	assert.Equal(t, 1, got.Attempts)

	ran, err := e.sims.RunOnce(ctx)
	require.NoError(t, err)
	assert.False(t, ran, "nothing left to run")
}

// dieMidRun leaves a simulation as a runner that died after claiming it
// would: running, with an expired lease.
func (e *env) dieMidRun(t *testing.T, id uuid.UUID) {
	t.Helper()
	_, err := e.pool.Exec(ctx, `UPDATE simulations SET status = 'running', attempts = attempts + 1,
		lease_until = now() - interval '1 second', started_at = now(), cutoff_at = now() WHERE id = $1`, id)
	require.NoError(t, err)
}

// A simulation whose runner died is run again once its lease runs out,
// with the cutoff of its first claim.
func TestExpiredLeaseIsRunAgain(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	sim, err := e.sims.Create(ctx, e.tenant, simulate.Request{Period: sep, PlanKey: "pro", Version: 2})
	require.NoError(t, err)
	e.dieMidRun(t, sim.ID)
	died, _ := e.get(t, sim.ID)

	ran, err := e.sims.RunOnce(ctx)
	require.NoError(t, err)
	require.True(t, ran)
	got, results := e.get(t, sim.ID)
	assert.Equal(t, simulate.StatusSucceeded, got.Status)
	assert.Equal(t, 2, got.Attempts)
	assert.True(t, died.CutoffAt.Equal(*got.CutoffAt))
	assert.Len(t, results, 3)
}

func TestLastAttemptLostFails(t *testing.T) {
	e := newEnv(t, simulate.Options{MaxAttempts: 1})
	sim, err := e.sims.Create(ctx, e.tenant, simulate.Request{Period: sep, PlanKey: "pro", Version: 2})
	require.NoError(t, err)
	e.dieMidRun(t, sim.ID)

	ran, err := e.sims.RunOnce(ctx)
	require.NoError(t, err)
	assert.False(t, ran)
	got, results := e.get(t, sim.ID)
	assert.Equal(t, simulate.StatusFailed, got.Status)
	assert.Equal(t, "attempts_exhausted", got.ErrorCode)
	assert.NotNil(t, got.FinishedAt)
	assert.Empty(t, results)
}

// An amount that cannot be billed fails the simulation for good, with a
// code, instead of retrying.
func TestUnbillableCandidateFails(t *testing.T) {
	e := newEnv(t, simulate.Options{})
	e.version(t, "pro", plan.VersionInput{
		Components: []rating.Component{{Name: "Tokens", MeterKey: "tokens", Model: rating.PerUnit, UnitPrice: d("999999999999999")}},
	}, false)

	sim, results := e.run(t, simulate.Request{Period: sep, PlanKey: "pro", Version: 3})
	assert.Equal(t, simulate.StatusFailed, sim.Status)
	assert.Equal(t, "amount_overflow", sim.ErrorCode)
	assert.Equal(t, 1, sim.Attempts)
	assert.Empty(t, results)
}
