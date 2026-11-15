package health_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/aggregate"
	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/health"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

// The health view's reads (FR-UI-06, ADR-0012).

func TestMain(m *testing.M) { pgtest.Main(m) }

var ctx = context.Background()

type env struct {
	pool   *pgxpool.Pool
	svc    *health.Service
	tenant uuid.UUID
	seq    int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := pgtest.NewDB(t)
	_, err := ingest.EnsureWindow(ctx, pool, time.Now())
	require.NoError(t, err)
	tn, _, err := auth.NewService(pool).CreateTenant(ctx, "T", "USD")
	require.NoError(t, err)
	return &env{pool: pool, svc: health.NewService(pool), tenant: tn.ID}
}

// ingestAt sends n events through an ingest service whose clock reads at,
// and flushes its stats.
func (e *env) ingestAt(t *testing.T, tenant uuid.UUID, at time.Time, n int) {
	t.Helper()
	stats := ingest.NewStats(e.pool)
	svc := ingest.NewService(e.pool, ingest.Options{Now: func() time.Time { return at }, Stats: stats})
	raw := make([]json.RawMessage, n)
	for i := range raw {
		e.seq++
		raw[i] = json.RawMessage(fmt.Sprintf(`{"event_id":"ev%d","customer_id":"cus_1","event_type":"llm.completion","occurred_at":%q,"properties":{}}`,
			e.seq, at.Format(time.RFC3339)))
	}
	_, err := svc.Ingest(ctx, tenant, raw)
	require.NoError(t, err)
	require.NoError(t, stats.Flush(ctx))
}

func TestIngestBuckets(t *testing.T) {
	e := newEnv(t)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	e.ingestAt(t, e.tenant, hour.Add(5*time.Minute), 2)
	e.ingestAt(t, e.tenant, hour.Add(40*time.Minute), 3)
	e.ingestAt(t, e.tenant, hour.Add(time.Hour+time.Minute), 1)

	got, err := e.svc.Ingest(ctx, e.tenant, hour, hour.Add(3*time.Hour), "hour")
	require.NoError(t, err)
	assert.Equal(t, []health.Bucket{
		{Start: hour, Accepted: 5},
		{Start: hour.Add(time.Hour), Accepted: 1},
	}, utc(got))

	got, err = e.svc.Ingest(ctx, e.tenant, hour, hour.Add(time.Hour), "minute")
	require.NoError(t, err)
	assert.Equal(t, []health.Bucket{
		{Start: hour.Add(5 * time.Minute), Accepted: 2},
		{Start: hour.Add(40 * time.Minute), Accepted: 3},
	}, utc(got))

	// [from, to): the end is left out.
	got, err = e.svc.Ingest(ctx, e.tenant, hour, hour.Add(40*time.Minute), "minute")
	require.NoError(t, err)
	assert.Len(t, got, 1)

	other, _, err := auth.NewService(e.pool).CreateTenant(ctx, "Other", "USD")
	require.NoError(t, err)
	got, err = e.svc.Ingest(ctx, other.ID, hour, hour.Add(3*time.Hour), "hour")
	require.NoError(t, err)
	assert.Empty(t, got, "FR-AUTH-04")
}

func utc(bs []health.Bucket) []health.Bucket {
	for i := range bs {
		bs[i].Start = bs[i].Start.UTC()
	}
	return bs
}

func TestIngestBucketsValidates(t *testing.T) {
	e := newEnv(t)
	now := time.Now().UTC()
	for name, c := range map[string]struct {
		from, to    time.Time
		granularity string
	}{
		"unknown granularity": {now.Add(-time.Hour), now, "week"},
		"empty range":         {now, now, "hour"},
		"minutes over 2 days": {now.Add(-49 * time.Hour), now, "minute"},
		"hours over 90 days":  {now.Add(-91 * 24 * time.Hour), now, "hour"},
		"days over 400 days":  {now.Add(-401 * 24 * time.Hour), now, "day"},
	} {
		_, err := e.svc.Ingest(ctx, e.tenant, c.from, c.to, c.granularity)
		var verr *validate.Error
		assert.ErrorAs(t, err, &verr, name)
	}
}

func TestPipeline(t *testing.T) {
	e := newEnv(t)
	for _, key := range []string{"tokens", "calls"} {
		_, err := meter.NewService(e.pool).Create(ctx, e.tenant, meter.Definition{Key: key, EventType: "llm.completion", Aggregation: meter.Count})
		require.NoError(t, err)
	}
	e.ingestAt(t, e.tenant, time.Now(), 3)

	p, err := e.svc.Pipeline(ctx, e.tenant)
	require.NoError(t, err)
	require.Len(t, p.Meters, 2)
	assert.Equal(t, "calls", p.Meters[0].Meter, "by key")
	for _, m := range p.Meters {
		assert.Nil(t, m.RolledUpThrough, "never rolled up")
		assert.EqualValues(t, 3, m.PendingEvents)
		assert.GreaterOrEqual(t, m.LagSeconds, int64(0))
	}

	require.NoError(t, aggregate.NewWorker(e.pool, aggregate.Options{}).RunOnce(ctx))
	p, err = e.svc.Pipeline(ctx, e.tenant)
	require.NoError(t, err)
	for _, m := range p.Meters {
		assert.NotNil(t, m.RolledUpThrough)
		assert.Zero(t, m.PendingEvents)
		assert.Zero(t, m.LagSeconds)
	}
	assert.Zero(t, p.ChecksOK)
	assert.Empty(t, p.RecentChecks)
}

func TestPipelineReportsChecks(t *testing.T) {
	e := newEnv(t)
	other, _, err := auth.NewService(e.pool).CreateTenant(ctx, "Other", "USD")
	require.NoError(t, err)
	insert := func(tenant uuid.UUID, outcome, detail string, ago time.Duration) {
		_, err := e.pool.Exec(ctx, `INSERT INTO reconciliation_checks
			(id, tenant_id, invoice_id, customer_external_id, period_start, cutoff_at, outcome, detail, checked_at)
			VALUES ($1, $2, $3, 'cus_1', '2026-09-01', now(), $4, nullif($5, ''), now() - $6::interval)`,
			uuid.New(), tenant, uuid.New(), outcome, detail, fmt.Sprintf("%d seconds", int(ago.Seconds())))
		require.NoError(t, err)
	}
	insert(e.tenant, "ok", "", 40*24*time.Hour) // older than 30 days: listed, not counted
	insert(e.tenant, "ok", "", time.Hour)
	insert(e.tenant, "mismatch", "meter tokens, hour 2026-09-03T00:00:00Z", time.Minute)
	insert(other.ID, "mismatch", "not yours", time.Second)

	p, err := e.svc.Pipeline(ctx, e.tenant)
	require.NoError(t, err)
	assert.EqualValues(t, 1, p.ChecksOK)
	assert.EqualValues(t, 1, p.ChecksMismatch)
	require.Len(t, p.RecentChecks, 3)
	assert.Equal(t, "mismatch", p.RecentChecks[0].Outcome, "newest first")
	assert.Equal(t, "meter tokens, hour 2026-09-03T00:00:00Z", p.RecentChecks[0].Detail)
	assert.Equal(t, "2026-09", p.RecentChecks[0].Period.String())
}
