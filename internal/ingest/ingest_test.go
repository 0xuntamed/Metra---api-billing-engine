package ingest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

// Idempotency tests (FR-ING-03..05, INV-1). Written before the ingest code,
// as rule 15.1.3 requires.

func TestMain(m *testing.M) { pgtest.Main(m) }

// now is the service clock in these tests. Partitions cover its window.
var now = time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)

type env struct {
	pool   *pgxpool.Pool
	svc    *ingest.Service
	tenant uuid.UUID
}

func newEnv(t testing.TB) *env {
	t.Helper()
	pool := pgtest.NewDB(t)
	_, err := ingest.EnsureWindow(context.Background(), pool, now)
	require.NoError(t, err)
	return &env{
		pool:   pool,
		svc:    ingest.NewService(pool, ingest.Options{Now: func() time.Time { return now }}),
		tenant: newTenant(t, pool),
	}
}

func newTenant(t testing.TB, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	tenant, _, err := auth.NewService(pool).CreateTenant(context.Background(), "T", "USD")
	require.NoError(t, err)
	return tenant.ID
}

// ev builds one event as a client would send it.
func ev(id string, at time.Time, props string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(
		`{"event_id":%q,"customer_id":"cus_1","event_type":"llm.completion","occurred_at":%q,"properties":%s}`,
		id, at.Format(time.RFC3339Nano), props))
}

func batch(events ...json.RawMessage) []json.RawMessage { return events }

func statuses(rs []ingest.Result) []ingest.Status {
	out := make([]ingest.Status, len(rs))
	for i, r := range rs {
		out[i] = r.Status
	}
	return out
}

func (e *env) ingest(t testing.TB, events []json.RawMessage) []ingest.Result {
	t.Helper()
	rs, err := e.svc.Ingest(context.Background(), e.tenant, events)
	require.NoError(t, err)
	require.Len(t, rs, len(events))
	return rs
}

// counts returns the rows in events and event_keys for the tenant.
func (e *env) counts(t testing.TB, tenant uuid.UUID) (events, keys int) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE tenant_id = $1`, tenant).Scan(&events))
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT count(*) FROM event_keys WHERE tenant_id = $1`, tenant).Scan(&keys))
	return events, keys
}

// assertKeysMatchEvents checks INV-1: each dedup key has exactly one event
// row with the same id, hash, and occurred_at, and the reverse.
func (e *env) assertKeysMatchEvents(t testing.TB) {
	t.Helper()
	var orphans int
	require.NoError(t, e.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM event_keys k
		FULL JOIN events e
		  ON e.tenant_id = k.tenant_id AND e.event_id = k.event_id AND e.id = k.event_uuid
		 AND e.occurred_at = k.occurred_at AND e.payload_hash = k.payload_hash
		WHERE k.event_id IS NULL OR e.id IS NULL`).Scan(&orphans))
	assert.Zero(t, orphans, "event_keys and events must match one to one (INV-1)")
}

// Phase 1 acceptance (FR-ING-03).
func TestSameBatchTwiceIsDuplicate(t *testing.T) {
	e := newEnv(t)
	b := batch(
		ev("e1", now, `{"tokens":10}`),
		ev("e2", now, `{"tokens":20}`),
		ev("e3", now, `{"tokens":30}`),
	)

	assert.Equal(t, []ingest.Status{"accepted", "accepted", "accepted"}, statuses(e.ingest(t, b)))
	assert.Equal(t, []ingest.Status{"duplicate", "duplicate", "duplicate"}, statuses(e.ingest(t, b)))

	events, keys := e.counts(t, e.tenant)
	assert.Equal(t, 3, events, "no extra rows in events")
	assert.Equal(t, 3, keys, "no extra rows in event_keys")
	e.assertKeysMatchEvents(t)
}

// Phase 1 acceptance (FR-ING-04).
func TestSameIDDifferentPayloadIsConflict(t *testing.T) {
	e := newEnv(t)
	e.ingest(t, batch(ev("e1", now, `{"tokens":10}`)))

	rs := e.ingest(t, batch(ev("e1", now, `{"tokens":11}`)))
	assert.Equal(t, ingest.StatusConflict, rs[0].Status)

	var props string
	require.NoError(t, e.pool.QueryRow(context.Background(),
		`SELECT properties::text FROM events WHERE tenant_id = $1 AND event_id = 'e1'`, e.tenant).Scan(&props))
	assert.JSONEq(t, `{"tokens":10}`, props, "never overwrite")
	events, keys := e.counts(t, e.tenant)
	assert.Equal(t, []int{1, 1}, []int{events, keys})
}

// Phase 1 acceptance (FR-ING-10): a different occurred_at lands in another
// month's partition, so only event_keys can catch it.
func TestSameIDDifferentMonthIsConflict(t *testing.T) {
	e := newEnv(t)
	e.ingest(t, batch(ev("e1", now, `{}`)))

	rs := e.ingest(t, batch(ev("e1", now.AddDate(0, -1, 0), `{}`)))
	assert.Equal(t, ingest.StatusConflict, rs[0].Status)
	events, keys := e.counts(t, e.tenant)
	assert.Equal(t, []int{1, 1}, []int{events, keys})
}

// A retry that serializes the same content differently is a duplicate
// (ADR-0003): key order, whitespace, number form, and time zone.
func TestEquivalentPayloadIsDuplicate(t *testing.T) {
	e := newEnv(t)
	e.ingest(t, batch(ev("e1", now, `{"model":"large","tokens":1000,"price":1.50}`)))

	plus5 := now.In(time.FixedZone("", 5*3600))
	same := json.RawMessage(fmt.Sprintf(
		`{ "properties": { "tokens": 1e3, "price": 1.5, "model": "large" },
		   "occurred_at": %q, "event_type": "llm.completion", "customer_id": "cus_1", "event_id": "e1" }`,
		plus5.Format(time.RFC3339)))
	assert.Equal(t, ingest.StatusDuplicate, e.ingest(t, batch(same))[0].Status)
}

func TestRepeatsInsideOneBatch(t *testing.T) {
	e := newEnv(t)
	rs := e.ingest(t, batch(
		ev("e1", now, `{"tokens":1}`),
		ev("e1", now, `{"tokens":1}`),
		ev("e1", now, `{"tokens":2}`),
		ev("e2", now, `{}`),
	))
	assert.Equal(t, []ingest.Status{"accepted", "duplicate", "conflict", "accepted"}, statuses(rs))
	events, keys := e.counts(t, e.tenant)
	assert.Equal(t, []int{2, 2}, []int{events, keys})
}

// A repeat inside a batch is judged against the stored payload, even when
// the first copy in the batch was itself a conflict.
func TestRepeatsInsideBatchAgainstStoredEvent(t *testing.T) {
	e := newEnv(t)
	e.ingest(t, batch(ev("e1", now, `{"tokens":1}`)))
	rs := e.ingest(t, batch(
		ev("e1", now, `{"tokens":2}`),
		ev("e1", now, `{"tokens":1}`),
	))
	assert.Equal(t, []ingest.Status{"conflict", "duplicate"}, statuses(rs))
}

// Phase 1 acceptance (FR-ING-05): one bad event does not fail the batch.
func TestBadEventsDoNotFailBatch(t *testing.T) {
	e := newEnv(t)
	big := fmt.Sprintf(`{"pad":%q}`, strings.Repeat("x", ingest.MaxEventBytes))

	cases := []struct {
		raw    string
		reason string
	}{
		{string(ev("good1", now, `{}`)), ""},
		{`{"customer_id":"c","event_type":"t","occurred_at":"2026-10-15T00:00:00Z"}`, "event_id"},
		{`{"event_id":"x1","event_type":"t","occurred_at":"2026-10-15T00:00:00Z"}`, "customer_id"},
		{`{"event_id":"x2","customer_id":"c","occurred_at":"2026-10-15T00:00:00Z"}`, "event_type"},
		{`{"event_id":"x3","customer_id":"c","event_type":"t"}`, "occurred_at"},
		{`{"event_id":"x4","customer_id":"c","event_type":"t","occurred_at":"yesterday"}`, "occurred_at"},
		{`{"event_id":"x5","customer_id":"c","event_type":"t","occurred_at":"2026-10-15T00:00:00"}`, "occurred_at"},
		{string(ev("x6", now.Add(ingest.DefaultMaxFuture+time.Second), `{}`)), "future"},
		{string(ev("x7", time.Date(1969, 12, 31, 0, 0, 0, 0, time.UTC), `{}`)), "1970"},
		{string(ev("x8", now, `[1,2]`)), "properties"},
		{string(ev("x9", now, `"str"`)), "properties"},
		{string(ev("x10", now, big)), "16 KB"},
		{`{"event_id":"x11","customer_id":"c","event_type":"t","occurred_at":"2026-10-15T00:00:00Z","ingested_at":"2020-01-01T00:00:00Z"}`, "ingested_at"},
		{`{"event_id":"x12\u0000","customer_id":"c","event_type":"t","occurred_at":"2026-10-15T00:00:00Z"}`, "event_id"},
		{string(ev("x13", now, `{"a":"b\u0000"}`)), "properties"},
		{string(ev("x14", now, `{"n":1e5000}`)), "properties"},
		{string(ev(strings.Repeat("x", 256), now, `{}`)), "event_id"},
		{`[]`, "object"},
		{`"not an event"`, "object"},
		{string(ev("good2", now, `{}`)), ""},
	}
	in := make([]json.RawMessage, len(cases))
	for i, c := range cases {
		in[i] = json.RawMessage(c.raw)
	}

	rs := e.ingest(t, in)
	for i, c := range cases {
		if c.reason == "" {
			assert.Equal(t, ingest.StatusAccepted, rs[i].Status, "case %d", i)
			continue
		}
		assert.Equal(t, ingest.StatusInvalid, rs[i].Status, "case %d: %s", i, c.raw)
		assert.Contains(t, rs[i].Reason, c.reason, "case %d", i)
	}
	events, _ := e.counts(t, e.tenant)
	assert.Equal(t, 2, events)
}

// FR-ING-08: the limit itself is allowed; one second past it is not.
func TestFutureLimitBoundary(t *testing.T) {
	e := newEnv(t)
	rs := e.ingest(t, batch(
		ev("at-limit", now.Add(ingest.DefaultMaxFuture), `{}`),
		ev("past-limit", now.Add(ingest.DefaultMaxFuture+time.Second), `{}`),
	))
	assert.Equal(t, []ingest.Status{"accepted", "invalid"}, statuses(rs))
}

// FR-ING-01.
func TestBatchSizeLimits(t *testing.T) {
	e := newEnv(t)
	_, err := e.svc.Ingest(context.Background(), e.tenant, nil)
	require.ErrorIs(t, err, ingest.ErrBatchSize)

	full := make([]json.RawMessage, ingest.MaxBatchEvents+1)
	for i := range full {
		full[i] = ev(fmt.Sprintf("b%04d", i), now, `{}`)
	}
	_, err = e.svc.Ingest(context.Background(), e.tenant, full)
	require.ErrorIs(t, err, ingest.ErrBatchSize)

	rs := e.ingest(t, full[:ingest.MaxBatchEvents])
	assert.Len(t, rs, ingest.MaxBatchEvents)
}

// Phase 1 acceptance (INV-1): parallel requests with the same event_id give
// exactly one accepted.
func TestConcurrentSameEventID(t *testing.T) {
	e := newEnv(t)
	const n = 20
	results := make([]ingest.Status, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			rs, err := e.svc.Ingest(context.Background(), e.tenant, batch(ev("same", now, `{"tokens":5}`)))
			if assert.NoError(t, err) {
				results[i] = rs[0].Status
			}
		})
	}
	wg.Wait()

	accepted := 0
	for _, s := range results {
		if s == ingest.StatusAccepted {
			accepted++
		} else {
			assert.Equal(t, ingest.StatusDuplicate, s)
		}
	}
	assert.Equal(t, 1, accepted)
	events, keys := e.counts(t, e.tenant)
	assert.Equal(t, []int{1, 1}, []int{events, keys})
}

// Overlapping batches that list keys in opposite orders must not deadlock.
func TestOverlappingBatchesDoNotDeadlock(t *testing.T) {
	e := newEnv(t)
	var forward, backward []json.RawMessage
	for i := range 200 {
		forward = append(forward, ev(fmt.Sprintf("k%03d", i), now, `{}`))
		backward = append(backward, ev(fmt.Sprintf("k%03d", 199-i), now, `{}`))
	}
	var wg sync.WaitGroup
	for round := range 10 {
		for _, b := range [][]json.RawMessage{forward, backward} {
			wg.Go(func() {
				_, err := e.svc.Ingest(context.Background(), e.tenant, b)
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) {
					t.Errorf("round %d: postgres error %s: %s", round, pgErr.Code, pgErr.Message)
				} else {
					assert.NoError(t, err)
				}
			})
		}
	}
	wg.Wait()
	events, _ := e.counts(t, e.tenant)
	assert.Equal(t, 200, events)
	e.assertKeysMatchEvents(t)
}

// Dedup keys are per tenant (FR-AUTH-02).
func TestSameEventIDInTwoTenants(t *testing.T) {
	e := newEnv(t)
	other := newTenant(t, e.pool)
	e.ingest(t, batch(ev("e1", now, `{}`)))

	rs, err := e.svc.Ingest(context.Background(), other, batch(ev("e1", now, `{"x":1}`)))
	require.NoError(t, err)
	assert.Equal(t, ingest.StatusAccepted, rs[0].Status)
}

// FR-ING-06: ingested_at comes from the database clock.
func TestIngestedAtSetByDatabase(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var before, after, ingested time.Time
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&before))
	e.ingest(t, batch(ev("e1", now, `{}`)))
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&after))
	require.NoError(t, e.pool.QueryRow(ctx,
		`SELECT ingested_at FROM events WHERE tenant_id = $1`, e.tenant).Scan(&ingested))
	assert.False(t, ingested.Before(before) || ingested.After(after), "ingested_at %v not in [%v, %v]", ingested, before, after)
}

// FR-ING-07: events and dedup keys are append-only, even for direct SQL.
func TestEventsAreAppendOnly(t *testing.T) {
	e := newEnv(t)
	e.ingest(t, batch(ev("e1", now, `{}`)))
	ctx := context.Background()

	for _, stmt := range []string{
		`UPDATE events SET event_type = 'x'`,
		`DELETE FROM events`,
		`TRUNCATE events`,
		`UPDATE event_keys SET event_id = 'x'`,
		`DELETE FROM event_keys`,
		`TRUNCATE event_keys`,
	} {
		_, err := e.pool.Exec(ctx, stmt)
		var pgErr *pgconn.PgError
		if assert.ErrorAs(t, err, &pgErr, stmt) {
			assert.Equal(t, "23001", pgErr.Code, stmt) // restrict_violation
		}
	}
	events, keys := e.counts(t, e.tenant)
	assert.Equal(t, []int{1, 1}, []int{events, keys})
}
