package plan_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/money"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/rating"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

var (
	ctx     = context.Background()
	octFrom = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	octTo   = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
)

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func dp(s string) *decimal.Decimal {
	v := d(s)
	return &v
}

type env struct {
	pool   *pgxpool.Pool
	plans  *plan.Service
	tenant uuid.UUID
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := pgtest.NewDB(t)
	e := &env{pool: pool, plans: plan.NewService(pool)}
	e.tenant = e.newTenant(t)
	return e
}

// newTenant creates a tenant with a "tokens" meter and a customer "cus_1".
func (e *env) newTenant(t *testing.T) uuid.UUID {
	t.Helper()
	tn, _, err := auth.NewService(e.pool).CreateTenant(ctx, "T", "USD")
	require.NoError(t, err)
	_, err = meter.NewService(e.pool).Create(ctx, tn.ID, meter.Definition{
		Key: "tokens", EventType: "llm.completion", Aggregation: meter.Sum, ValueProperty: "tokens",
	})
	require.NoError(t, err)
	_, err = customer.NewService(e.pool).Create(ctx, tn.ID, "cus_1", "")
	require.NoError(t, err)
	return tn.ID
}

// workedExample is the plan of sections 8.3 plus a flat fee and a commit.
func workedExample() plan.VersionInput {
	return plan.VersionInput{
		MinimumCommit: dp("100.00"),
		Components: []rating.Component{
			{Name: "Platform fee", Model: rating.Flat, Amount: d("49.00")},
			{Name: "Tokens", MeterKey: "tokens", Model: rating.Graduated, Included: d("1000000"), Tiers: []rating.Tier{
				{UpTo: dp("5000000"), UnitPrice: d("0.0020")},
				{UpTo: dp("20000000"), UnitPrice: d("0.0015")},
				{UnitPrice: d("0.0010")},
			}},
		},
	}
}

func (e *env) publishedPlan(t *testing.T, key string) plan.Version {
	t.Helper()
	_, err := e.plans.CreatePlan(ctx, e.tenant, key, "Plan "+key)
	require.NoError(t, err)
	_, err = e.plans.CreateVersion(ctx, e.tenant, key, workedExample())
	require.NoError(t, err)
	v, err := e.plans.Publish(ctx, e.tenant, key, 1)
	require.NoError(t, err)
	return v
}

func TestPlansAndVersions(t *testing.T) {
	e := newEnv(t)
	_, err := e.plans.CreatePlan(ctx, e.tenant, "pro", "Pro")
	require.NoError(t, err)
	_, err = e.plans.CreatePlan(ctx, e.tenant, "pro", "Pro again")
	require.ErrorIs(t, err, plan.ErrExists)

	v1, err := e.plans.CreateVersion(ctx, e.tenant, "pro", workedExample())
	require.NoError(t, err)
	v2, err := e.plans.CreateVersion(ctx, e.tenant, "pro", workedExample())
	require.NoError(t, err)
	assert.Equal(t, []int{1, 2}, []int{v1.Version, v2.Version})
	assert.Equal(t, plan.StatusDraft, v1.Status)
	assert.Nil(t, v1.PublishedAt)

	// Round trip: what was stored is what rating reads.
	got, err := e.plans.GetVersion(ctx, e.tenant, "pro", 1)
	require.NoError(t, err)
	require.Len(t, got.Components, 2)
	tok := got.Components[1]
	assert.Equal(t, "Tokens", tok.Name)
	assert.Equal(t, "tokens", tok.MeterKey)
	assert.Equal(t, rating.Graduated, tok.Model)
	assert.True(t, d("1000000").Equal(tok.Included))
	require.Len(t, tok.Tiers, 3)
	assert.True(t, d("0.002").Equal(tok.Tiers[0].UnitPrice))
	assert.Nil(t, tok.Tiers[2].UpTo)
	assert.True(t, d("100").Equal(*got.MinimumCommit))
	assert.Empty(t, got.Components[0].MeterKey)

	p, err := e.plans.GetPlan(ctx, e.tenant, "pro")
	require.NoError(t, err)
	assert.Len(t, p.Versions, 2)
}

// The stored worked example rates to the spec's numbers end to end.
func TestStoredVersionRates(t *testing.T) {
	e := newEnv(t)
	v := e.publishedPlan(t, "pro")
	usd, _ := money.Lookup("USD")

	res, err := rating.Rate(rating.Input{Currency: usd, Period: rating.Period{Start: octFrom, End: octTo}, Parts: []rating.Part{
		{Start: octFrom, End: octTo, Version: v.Rating(), Usage: map[string]decimal.Decimal{"tokens": d("9000000")}},
	}})
	require.NoError(t, err)
	require.Len(t, res.Lines, 2, "usage far above the commit: no top-up")
	assert.Equal(t, int64(4900), res.Lines[0].AmountMinor)
	assert.Equal(t, int64(1_450_000), res.Lines[1].AmountMinor)
	assert.Equal(t, v.ID.String(), res.Lines[1].PlanVersionID)
	assert.Equal(t, v.Components[1].ID, res.Lines[1].ComponentID)
}

func TestCreateVersionValidation(t *testing.T) {
	e := newEnv(t)
	_, err := e.plans.CreatePlan(ctx, e.tenant, "pro", "Pro")
	require.NoError(t, err)
	other := e.newTenant(t)
	_, err = meter.NewService(e.pool).Create(ctx, other, meter.Definition{Key: "foreign", EventType: "x", Aggregation: meter.Count})
	require.NoError(t, err)

	for name, in := range map[string]plan.VersionInput{
		"no components": {},
		"bad tiers": {Components: []rating.Component{{Name: "T", MeterKey: "tokens", Model: rating.Graduated, Tiers: []rating.Tier{
			{UpTo: dp("10"), UnitPrice: d("1")},
		}}}},
		"unknown meter":        {Components: []rating.Component{{Name: "T", MeterKey: "nope", Model: rating.PerUnit, UnitPrice: d("1")}}},
		"other tenant's meter": {Components: []rating.Component{{Name: "T", MeterKey: "foreign", Model: rating.PerUnit, UnitPrice: d("1")}}},
		"negative commit":      {MinimumCommit: dp("-1"), Components: []rating.Component{{Name: "F", Model: rating.Flat, Amount: d("1")}}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := e.plans.CreateVersion(ctx, e.tenant, "pro", in)
			var vErr *validate.Error
			require.ErrorAs(t, err, &vErr)
		})
	}
	p, err := e.plans.GetPlan(ctx, e.tenant, "pro")
	require.NoError(t, err)
	assert.Empty(t, p.Versions, "a failed version leaves nothing behind")

	_, err = e.plans.CreateVersion(ctx, e.tenant, "nope", workedExample())
	require.ErrorIs(t, err, plan.ErrNotFound)
}

func TestPublishIsIdempotent(t *testing.T) {
	e := newEnv(t)
	v := e.publishedPlan(t, "pro")
	require.Equal(t, plan.StatusPublished, v.Status)
	require.NotNil(t, v.PublishedAt)

	again, err := e.plans.Publish(ctx, e.tenant, "pro", 1)
	require.NoError(t, err)
	assert.Equal(t, v.PublishedAt, again.PublishedAt)

	_, err = e.plans.Publish(ctx, e.tenant, "pro", 9)
	require.ErrorIs(t, err, plan.ErrNotFound)
}

// FR-PLN-01: a published version never changes, even through direct SQL.
func TestPublishedVersionsAreImmutable(t *testing.T) {
	e := newEnv(t)
	v := e.publishedPlan(t, "pro")
	for _, stmt := range []string{
		`UPDATE plan_versions SET minimum_commit = '1'`,
		`UPDATE plan_versions SET status = 'draft', published_at = NULL`,
		`DELETE FROM plan_versions`,
		`TRUNCATE plan_versions CASCADE`,
		`UPDATE price_components SET config = '{"amount":"0"}'`,
		`DELETE FROM price_components`,
		`UPDATE plans SET name = 'x'`,
		`INSERT INTO price_components (id, tenant_id, plan_version_id, position, name, model, config)
		 SELECT gen_random_uuid(), tenant_id, id, 99, 'sneaky', 'flat', '{"amount":"1"}' FROM plan_versions`,
	} {
		_, err := e.pool.Exec(ctx, stmt)
		var pgErr *pgconn.PgError
		if assert.ErrorAs(t, err, &pgErr, stmt) {
			assert.Equal(t, "23001", pgErr.Code, stmt)
		}
	}
	got, err := e.plans.GetVersion(ctx, e.tenant, "pro", 1)
	require.NoError(t, err)
	assert.Equal(t, v.Components, got.Components)
}

func TestSubscriptions(t *testing.T) {
	e := newEnv(t)
	e.publishedPlan(t, "pro")
	_, err := e.plans.CreateVersion(ctx, e.tenant, "pro", workedExample()) // version 2 stays a draft
	require.NoError(t, err)

	sub, err := e.plans.Subscribe(ctx, e.tenant, plan.SubscribeInput{CustomerExternalID: "cus_1", PlanKey: "pro", Version: 1, StartsAt: octFrom})
	require.NoError(t, err)
	assert.Equal(t, "cus_1", sub.CustomerExternalID)
	assert.Nil(t, sub.EndsAt)

	_, err = e.plans.Subscribe(ctx, e.tenant, plan.SubscribeInput{CustomerExternalID: "cus_1", PlanKey: "pro", Version: 1, StartsAt: octTo})
	require.ErrorIs(t, err, plan.ErrOverlap, "the first subscription is open-ended")

	for name, in := range map[string]plan.SubscribeInput{
		"draft version":    {CustomerExternalID: "cus_1", PlanKey: "pro", Version: 2, StartsAt: octTo},
		"unknown customer": {CustomerExternalID: "nobody", PlanKey: "pro", Version: 1, StartsAt: octTo},
		"unknown plan":     {CustomerExternalID: "cus_1", PlanKey: "nope", Version: 1, StartsAt: octTo},
		"unknown version":  {CustomerExternalID: "cus_1", PlanKey: "pro", Version: 7, StartsAt: octTo},
	} {
		_, err := e.plans.Subscribe(ctx, e.tenant, in)
		assert.Error(t, err, name)
	}
	_, err = e.plans.Subscribe(ctx, e.tenant, plan.SubscribeInput{CustomerExternalID: "cus_1", PlanKey: "pro", Version: 2, StartsAt: octTo})
	require.ErrorIs(t, err, plan.ErrDraft)

	ended, err := e.plans.EndSubscription(ctx, e.tenant, sub.ID, octTo)
	require.NoError(t, err)
	require.NotNil(t, ended.EndsAt)
	assert.True(t, octTo.Equal(*ended.EndsAt))
	_, err = e.plans.EndSubscription(ctx, e.tenant, sub.ID, octTo.Add(time.Hour))
	require.ErrorIs(t, err, plan.ErrEnded, "the end is set once")

	// After the end, a new subscription may start exactly there.
	next, err := e.plans.Subscribe(ctx, e.tenant, plan.SubscribeInput{CustomerExternalID: "cus_1", PlanKey: "pro", Version: 1, StartsAt: octTo})
	require.NoError(t, err)
	_, err = e.plans.EndSubscription(ctx, e.tenant, next.ID, octTo)
	var vErr *validate.Error
	require.ErrorAs(t, err, &vErr, "an end at or before the start is invalid")

	list, err := e.plans.ListSubscriptions(ctx, e.tenant, "cus_1")
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, sub.ID, list[0].ID)
}

// FR-PLN-06: concurrent overlapping requests cannot both win.
func TestConcurrentSubscribeOnlyOneWins(t *testing.T) {
	e := newEnv(t)
	e.publishedPlan(t, "pro")
	const n = 10
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = e.plans.Subscribe(ctx, e.tenant, plan.SubscribeInput{
				CustomerExternalID: "cus_1", PlanKey: "pro", Version: 1,
				StartsAt: octFrom.Add(time.Duration(i) * time.Hour),
			})
		})
	}
	wg.Wait()
	wins := 0
	for _, err := range errs {
		if err == nil {
			wins++
		} else {
			assert.ErrorIs(t, err, plan.ErrOverlap)
		}
	}
	assert.Equal(t, 1, wins)
}

// FR-PLN-07: a plan change ends the old subscription and starts the new one
// at the same instant, atomically.
func TestChangeSubscription(t *testing.T) {
	e := newEnv(t)
	e.publishedPlan(t, "basic")
	e.publishedPlan(t, "pro")
	_, err := e.plans.CreateVersion(ctx, e.tenant, "pro", workedExample()) // pro v2: draft
	require.NoError(t, err)
	mid := time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC)

	sub, err := e.plans.Subscribe(ctx, e.tenant, plan.SubscribeInput{CustomerExternalID: "cus_1", PlanKey: "basic", Version: 1, StartsAt: octFrom})
	require.NoError(t, err)

	// A failing change leaves the old subscription open.
	_, err = e.plans.ChangeSubscription(ctx, e.tenant, sub.ID, plan.ChangeInput{PlanKey: "pro", Version: 2, At: mid})
	require.ErrorIs(t, err, plan.ErrDraft)
	still, err := e.plans.GetSubscription(ctx, e.tenant, sub.ID)
	require.NoError(t, err)
	assert.Nil(t, still.EndsAt, "the failed change rolled back")

	changed, err := e.plans.ChangeSubscription(ctx, e.tenant, sub.ID, plan.ChangeInput{PlanKey: "pro", Version: 1, At: mid})
	require.NoError(t, err)
	assert.Equal(t, "pro", changed.PlanKey)
	assert.True(t, mid.Equal(changed.StartsAt))
	old, err := e.plans.GetSubscription(ctx, e.tenant, sub.ID)
	require.NoError(t, err)
	require.NotNil(t, old.EndsAt)
	assert.True(t, mid.Equal(*old.EndsAt))

	_, err = e.plans.ChangeSubscription(ctx, e.tenant, sub.ID, plan.ChangeInput{PlanKey: "pro", Version: 1, At: mid.Add(time.Hour)})
	require.ErrorIs(t, err, plan.ErrEnded)
}

// Subscriptions change only by setting their end once, even via SQL.
func TestSubscriptionRowsAreGuarded(t *testing.T) {
	e := newEnv(t)
	e.publishedPlan(t, "pro")
	_, err := e.plans.Subscribe(ctx, e.tenant, plan.SubscribeInput{CustomerExternalID: "cus_1", PlanKey: "pro", Version: 1, StartsAt: octFrom})
	require.NoError(t, err)
	for _, stmt := range []string{
		`UPDATE subscriptions SET starts_at = starts_at - interval '1 day'`,
		`DELETE FROM subscriptions`,
	} {
		_, err := e.pool.Exec(ctx, stmt)
		var pgErr *pgconn.PgError
		if assert.ErrorAs(t, err, &pgErr, stmt) {
			assert.Equal(t, "23001", pgErr.Code, stmt)
		}
	}
}

// FR-AUTH-02: plans and subscriptions are per tenant.
func TestPlanTenantIsolation(t *testing.T) {
	e := newEnv(t)
	e.publishedPlan(t, "pro")
	other := e.newTenant(t)

	_, err := e.plans.GetPlan(ctx, other, "pro")
	require.ErrorIs(t, err, plan.ErrNotFound)
	_, err = e.plans.Subscribe(ctx, other, plan.SubscribeInput{CustomerExternalID: "cus_1", PlanKey: "pro", Version: 1, StartsAt: octFrom})
	require.ErrorIs(t, err, plan.ErrNotFound, "another tenant's plan does not exist for this tenant")

	sub, err := e.plans.Subscribe(ctx, e.tenant, plan.SubscribeInput{CustomerExternalID: "cus_1", PlanKey: "pro", Version: 1, StartsAt: octFrom})
	require.NoError(t, err)
	_, err = e.plans.EndSubscription(ctx, other, sub.ID, octTo)
	require.ErrorIs(t, err, plan.ErrNotFound)
	_, err = e.plans.GetSubscription(ctx, other, sub.ID)
	require.ErrorIs(t, err, plan.ErrNotFound)
}

// FR-LIM-02: limits live in an immutable plan version.
func TestPlanLimits(t *testing.T) {
	e := newEnv(t)
	_, err := meter.NewService(e.pool).Create(ctx, e.tenant, meter.Definition{Key: "users", EventType: "x", Aggregation: meter.UniqueCount, ValueProperty: "user"})
	require.NoError(t, err)
	_, err = e.plans.CreatePlan(ctx, e.tenant, "pro", "Pro")
	require.NoError(t, err)
	fee := []rating.Component{{Name: "Fee", Model: rating.Flat, Amount: d("1")}}

	for name, limits := range map[string][]plan.Limit{
		"neither":        {{MeterKey: "tokens"}},
		"soft over hard": {{MeterKey: "tokens", Soft: dp("10"), Hard: dp("5")}},
		"negative":       {{MeterKey: "tokens", Hard: dp("-1")}},
		"twice":          {{MeterKey: "tokens", Hard: dp("1")}, {MeterKey: "tokens", Soft: dp("1")}},
		"unknown meter":  {{MeterKey: "nope", Hard: dp("1")}},
		"unique meter":   {{MeterKey: "users", Hard: dp("1")}},
	} {
		_, err := e.plans.CreateVersion(ctx, e.tenant, "pro", plan.VersionInput{Components: fee, Limits: limits})
		var vErr *validate.Error
		assert.ErrorAs(t, err, &vErr, name)
	}

	v, err := e.plans.CreateVersion(ctx, e.tenant, "pro", plan.VersionInput{Components: fee, Limits: []plan.Limit{{MeterKey: "tokens", Soft: dp("1000"), Hard: dp("2000")}}})
	require.NoError(t, err)
	require.Len(t, v.Limits, 1)
	assert.True(t, d("1000").Equal(*v.Limits[0].Soft))
	_, err = e.plans.Publish(ctx, e.tenant, "pro", v.Version)
	require.NoError(t, err)

	for _, stmt := range []string{
		`UPDATE plan_limits SET hard_limit = 1`,
		`DELETE FROM plan_limits`,
		`INSERT INTO plan_limits (plan_version_id, tenant_id, meter_id, hard_limit)
		 SELECT pl.plan_version_id, pl.tenant_id, m.id, 1 FROM plan_limits pl, meters m WHERE m.key = 'users'`,
	} {
		_, err := e.pool.Exec(ctx, stmt)
		var pgErr *pgconn.PgError
		if assert.ErrorAs(t, err, &pgErr, stmt) {
			assert.Equal(t, "23001", pgErr.Code, stmt)
		}
	}
}
