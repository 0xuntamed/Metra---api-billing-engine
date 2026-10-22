package ingest_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/ingest"
)

func TestMonth(t *testing.T) {
	m, err := ingest.ParseMonth("2026-12")
	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), m.Time())
	assert.Equal(t, "2027-01", m.Add(1).String())
	assert.Equal(t, "2026-10", ingest.MonthOf(time.Date(2026, 10, 31, 23, 59, 0, 0, time.UTC)).String())
	// 2026-11-01 01:00 at +02:00 is still October in UTC.
	assert.Equal(t, "2026-10", ingest.MonthOf(time.Date(2026, 11, 1, 1, 0, 0, 0, time.FixedZone("", 2*3600))).String())

	_, err = ingest.ParseMonth("2026-13")
	assert.Error(t, err)
}

func partitionExists(t *testing.T, e *env, name string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, e.pool.QueryRow(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok))
	return ok
}

// FR-ING-11: last month to two months ahead, idempotent.
func TestEnsureWindow(t *testing.T) {
	e := newEnv(t) // already ran EnsureWindow(now)
	for _, name := range []string{"events_p2026_09", "events_p2026_10", "events_p2026_11", "events_p2026_12"} {
		assert.True(t, partitionExists(t, e, name), name)
	}
	assert.False(t, partitionExists(t, e, "events_p2027_01"))

	created, err := ingest.EnsureWindow(context.Background(), e.pool, now)
	require.NoError(t, err)
	assert.Empty(t, created, "second run creates nothing")
}

// Several instances may run maintenance at once.
func TestEnsurePartitionsConcurrently(t *testing.T) {
	e := newEnv(t)
	from, _ := ingest.ParseMonth("2027-01")
	to, _ := ingest.ParseMonth("2027-06")

	var (
		mu    sync.Mutex
		total int
		wg    sync.WaitGroup
	)
	for range 5 {
		wg.Go(func() {
			created, err := ingest.EnsurePartitions(context.Background(), e.pool, from, to)
			assert.NoError(t, err)
			mu.Lock()
			total += len(created)
			mu.Unlock()
		})
	}
	wg.Wait()
	assert.Equal(t, 6, total, "each month created exactly once")
}

// FR-ING-11: an event outside every partition lands in DEFAULT, is
// reported, and blocks creating its month's partition.
func TestEventOutsidePartitionsGoesToDefault(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	old := time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, ingest.StatusAccepted, e.ingest(t, batch(ev("old", old, `{}`)))[0].Status)

	n, err := ingest.DefaultPartitionRows(ctx, e.pool)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	jan, _ := ingest.ParseMonth("2025-01")
	_, err = ingest.EnsurePartitions(ctx, e.pool, jan, jan)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "events_default")

	feb, _ := ingest.ParseMonth("2025-02")
	created, err := ingest.EnsurePartitions(ctx, e.pool, feb, feb)
	require.NoError(t, err, "other months are not blocked")
	assert.Equal(t, []string{"events_p2025_02"}, created)
}
