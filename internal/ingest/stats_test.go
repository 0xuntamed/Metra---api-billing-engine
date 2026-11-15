package ingest_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/ingest"
)

// Ingest stats for the health view (FR-UI-06, ADR-0012).

type statRow struct{ accepted, duplicate, conflict, invalid, late int64 }

func readStats(t *testing.T, pool *pgxpool.Pool, tenant uuid.UUID) map[time.Time]statRow {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT minute, accepted, duplicate, conflict, invalid, late FROM ingest_stats WHERE tenant_id = $1`, tenant)
	require.NoError(t, err)
	defer rows.Close()
	out := map[time.Time]statRow{}
	for rows.Next() {
		var m time.Time
		var r statRow
		require.NoError(t, rows.Scan(&m, &r.accepted, &r.duplicate, &r.conflict, &r.invalid, &r.late))
		out[m.UTC()] = r
	}
	require.NoError(t, rows.Err())
	return out
}

func newStatsEnv(t *testing.T, clock *time.Time) (*env, *ingest.Stats) {
	t.Helper()
	e := newEnv(t)
	stats := ingest.NewStats(e.pool)
	e.svc = ingest.NewService(e.pool, ingest.Options{Now: func() time.Time { return *clock }, Stats: stats})
	return e, stats
}

// Each outcome is counted in the minute it happened. Late means accepted
// for a month that had ended.
func TestStatsCountOutcomes(t *testing.T) {
	clock := now
	e, stats := newStatsEnv(t, &clock)
	september := time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)

	e.ingest(t, batch(ev("a", now, `{}`), ev("b", september, `{}`), ev("c", september, `{}`)))
	e.ingest(t, batch(
		ev("a", now, `{}`),            // duplicate
		ev("b", september, `{"x":1}`), // conflict
		[]byte(`{"event_id":"bad"}`),  // invalid
		ev("d", now, `{}`),            // accepted
	))
	clock = now.Add(time.Minute)
	e.ingest(t, batch(ev("e", september, `{}`)))
	require.NoError(t, stats.Flush(context.Background()))

	minute := now.Truncate(time.Minute)
	assert.Equal(t, map[time.Time]statRow{
		minute:                  {accepted: 4, duplicate: 1, conflict: 1, invalid: 1, late: 2},
		minute.Add(time.Minute): {accepted: 1, late: 1},
	}, readStats(t, e.pool, e.tenant))

	// A batch with only invalid events is counted too.
	e.ingest(t, batch([]byte(`{}`)))
	require.NoError(t, stats.Flush(context.Background()))
	assert.Equal(t, statRow{accepted: 1, late: 1, invalid: 1}, readStats(t, e.pool, e.tenant)[minute.Add(time.Minute)])
}

// Flushes add up, so any number of API processes can share the rows, and a
// flush with nothing to write is a no-op.
func TestStatsAddUpAcrossProcesses(t *testing.T) {
	clock := now
	e, stats := newStatsEnv(t, &clock)
	other := ingest.NewStats(e.pool)
	second := ingest.NewService(e.pool, ingest.Options{Now: func() time.Time { return clock }, Stats: other})

	e.ingest(t, batch(ev("a", now, `{}`)))
	_, err := second.Ingest(context.Background(), e.tenant, batch(ev("b", now, `{}`), ev("a", now, `{}`)))
	require.NoError(t, err)
	require.NoError(t, stats.Flush(context.Background()))
	require.NoError(t, other.Flush(context.Background()))
	require.NoError(t, other.Flush(context.Background()))

	assert.Equal(t, statRow{accepted: 2, duplicate: 1}, readStats(t, e.pool, e.tenant)[now.Truncate(time.Minute)])
}

// A failed flush keeps its counts for the next one.
func TestStatsSurviveAFailedFlush(t *testing.T) {
	clock := now
	e, stats := newStatsEnv(t, &clock)
	e.ingest(t, batch(ev("a", now, `{}`)))

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	require.Error(t, stats.Flush(cancelled))
	assert.Empty(t, readStats(t, e.pool, e.tenant))

	e.ingest(t, batch(ev("b", now, `{}`)))
	require.NoError(t, stats.Flush(context.Background()))
	assert.Equal(t, statRow{accepted: 2}, readStats(t, e.pool, e.tenant)[now.Truncate(time.Minute)])
}

// FR-AUTH-04: each tenant's counts are its own.
func TestStatsPerTenant(t *testing.T) {
	clock := now
	e, stats := newStatsEnv(t, &clock)
	other := newTenant(t, e.pool)
	e.ingest(t, batch(ev("a", now, `{}`)))
	_, err := e.svc.Ingest(context.Background(), other, batch(ev("a", now, `{}`), ev("b", now, `{}`)))
	require.NoError(t, err)
	require.NoError(t, stats.Flush(context.Background()))

	minute := now.Truncate(time.Minute)
	assert.Equal(t, statRow{accepted: 1}, readStats(t, e.pool, e.tenant)[minute])
	assert.Equal(t, statRow{accepted: 2}, readStats(t, e.pool, other)[minute])
}
