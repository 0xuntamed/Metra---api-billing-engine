package meter_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

var (
	// Late enough that an event at `to` is within the 7-day future limit.
	now  = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	from = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	to   = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
)

type env struct {
	pool   *pgxpool.Pool
	meters *meter.Service
	ingest *ingest.Service
	tenant uuid.UUID
	seq    int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := pgtest.NewDB(t)
	_, err := ingest.EnsureWindow(context.Background(), pool, now)
	require.NoError(t, err)
	return &env{
		pool:   pool,
		meters: meter.NewService(pool),
		ingest: ingest.NewService(pool, ingest.Options{Now: func() time.Time { return now }}),
		tenant: newTenant(t, pool),
	}
}

func newTenant(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	tn, _, err := auth.NewService(pool).CreateTenant(context.Background(), "T", "USD")
	require.NoError(t, err)
	return tn.ID
}

// send ingests one event and requires it to be accepted.
func (e *env) send(t *testing.T, tenant uuid.UUID, customer, eventType string, at time.Time, props string) {
	t.Helper()
	e.seq++
	raw := json.RawMessage(fmt.Sprintf(
		`{"event_id":"ev%d","customer_id":%q,"event_type":%q,"occurred_at":%q,"properties":%s}`,
		e.seq, customer, eventType, at.Format(time.RFC3339Nano), props))
	rs, err := e.ingest.Ingest(context.Background(), tenant, []json.RawMessage{raw})
	require.NoError(t, err)
	require.Equal(t, ingest.StatusAccepted, rs[0].Status, rs[0].Reason)
}

func (e *env) create(t *testing.T, d meter.Definition) meter.Meter {
	t.Helper()
	m, err := e.meters.Create(context.Background(), e.tenant, d)
	require.NoError(t, err)
	return m
}

func (e *env) usage(t *testing.T, m meter.Meter, w meter.Window) meter.Usage {
	t.Helper()
	u, err := e.meters.Aggregate(context.Background(), e.tenant, m, w)
	require.NoError(t, err)
	return u
}

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// seed loads the fixture shared by the aggregation tests.
func seed(t *testing.T, e *env) {
	t.Helper()
	at := from.Add(time.Hour)
	for _, p := range []string{
		`{"model":"large","tokens":10,"user":"u1"}`,
		`{"model":"small","tokens":20,"user":"u2"}`,
		`{"model":"large","tokens":30,"user":"u1"}`,
		`{"model":"large","user":"u3"}`,                  // tokens missing
		`{"model":"large","tokens":"40","user":"u3"}`,    // tokens not a number
		`{"model":"large","tokens":1.5,"user":true}`,     // decimal tokens
		`{"model":"large","tokens":null,"user":{"x":1}}`, // null tokens, object user
		`{"model":["large"],"tokens":1000}`,              // array never matches a filter
	} {
		e.send(t, e.tenant, "cus_1", "llm.completion", at, p)
	}
	// Noise that must never be counted for cus_1 / llm.completion in October.
	e.send(t, e.tenant, "cus_2", "llm.completion", at, `{"model":"large","tokens":1000}`)
	e.send(t, e.tenant, "cus_1", "embedding", at, `{"model":"large","tokens":1000}`)
	e.send(t, e.tenant, "cus_1", "llm.completion", from.Add(-time.Microsecond), `{"model":"large","tokens":1000}`)
	e.send(t, e.tenant, "cus_1", "llm.completion", to, `{"model":"large","tokens":1000}`)
	e.send(t, newTenant(t, e.pool), "cus_1", "llm.completion", at, `{"model":"large","tokens":1000}`)
}

func window() meter.Window {
	return meter.Window{CustomerExternalID: "cus_1", From: from, To: to}
}

// FR-MTR-02, FR-MTR-03, FR-MTR-05.
func TestAggregations(t *testing.T) {
	e := newEnv(t)
	seed(t, e)
	large := json.RawMessage(`{"model":"large"}`)

	cases := []struct {
		name string
		def  meter.Definition
		want meter.Usage
	}{
		{"count all", meter.Definition{Aggregation: meter.Count},
			meter.Usage{Value: dec("8"), Matched: 8}},
		{"count large", meter.Definition{Aggregation: meter.Count, Filters: large},
			meter.Usage{Value: dec("6"), Matched: 6}},
		{"count in", meter.Definition{Aggregation: meter.Count, Filters: json.RawMessage(`{"model":["large","small"]}`)},
			meter.Usage{Value: dec("7"), Matched: 7}},
		{"count two filters", meter.Definition{Aggregation: meter.Count, Filters: json.RawMessage(`{"model":"large","user":"u1"}`)},
			meter.Usage{Value: dec("2"), Matched: 2}},
		{"count no match", meter.Definition{Aggregation: meter.Count, Filters: json.RawMessage(`{"model":"medium"}`)},
			meter.Usage{Value: dec("0")}},
		{"count missing filter prop", meter.Definition{Aggregation: meter.Count, Filters: json.RawMessage(`{"region":"eu"}`)},
			meter.Usage{Value: dec("0")}},
		{"sum large", meter.Definition{Aggregation: meter.Sum, ValueProperty: "tokens", Filters: large},
			meter.Usage{Value: dec("41.5"), Matched: 3, IgnoredMissing: 1, IgnoredInvalid: 2}},
		{"sum all", meter.Definition{Aggregation: meter.Sum, ValueProperty: "tokens"},
			meter.Usage{Value: dec("1061.5"), Matched: 5, IgnoredMissing: 1, IgnoredInvalid: 2}},
		{"max large", meter.Definition{Aggregation: meter.Max, ValueProperty: "tokens", Filters: large},
			meter.Usage{Value: dec("30"), Matched: 3, IgnoredMissing: 1, IgnoredInvalid: 2}},
		{"unique users", meter.Definition{Aggregation: meter.UniqueCount, ValueProperty: "user"},
			// u1, u2, u3, true; the object is invalid, the last event has no user.
			meter.Usage{Value: dec("4"), Matched: 6, IgnoredMissing: 1, IgnoredInvalid: 1}},
		{"unique models", meter.Definition{Aggregation: meter.UniqueCount, ValueProperty: "model"},
			meter.Usage{Value: dec("2"), Matched: 7, IgnoredInvalid: 1}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.def.Key = fmt.Sprintf("m%d", i)
			c.def.EventType = "llm.completion"
			got := e.usage(t, e.create(t, c.def), window())
			assert.True(t, c.want.Value.Equal(got.Value), "value: want %s, got %s", c.want.Value, got.Value)
			c.want.Value = got.Value
			assert.Equal(t, c.want, got)
		})
	}
}

// Numbers compare by value: filter 1.0 matches property 1 (ADR-0003).
func TestFilterNumbersAndBooleans(t *testing.T) {
	e := newEnv(t)
	at := from.Add(time.Hour)
	e.send(t, e.tenant, "cus_1", "call", at, `{"tier":1,"beta":true}`)
	e.send(t, e.tenant, "cus_1", "call", at, `{"tier":2,"beta":false}`)
	e.send(t, e.tenant, "cus_1", "call", at, `{"tier":"1"}`)

	tier := e.create(t, meter.Definition{Key: "tier1", EventType: "call", Aggregation: meter.Count,
		Filters: json.RawMessage(`{"tier":[1.0]}`)})
	assert.Equal(t, int64(1), e.usage(t, tier, window()).Matched, "string \"1\" is not the number 1")

	beta := e.create(t, meter.Definition{Key: "beta", EventType: "call", Aggregation: meter.Count,
		Filters: json.RawMessage(`{"beta":true}`)})
	assert.Equal(t, int64(1), e.usage(t, beta, window()).Matched)
}

// The window is half-open, and the cutoff uses ingested_at (TL-4).
func TestWindowAndCutoff(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.create(t, meter.Definition{Key: "calls", EventType: "call", Aggregation: meter.Count})

	e.send(t, e.tenant, "cus_1", "call", from, `{}`)
	e.send(t, e.tenant, "cus_1", "call", to.Add(-time.Microsecond), `{}`)
	var cutoff time.Time
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&cutoff))
	e.send(t, e.tenant, "cus_1", "call", from.Add(time.Hour), `{}`) // ingested after cutoff

	assert.Equal(t, int64(3), e.usage(t, m, window()).Matched)
	w := window()
	w.Cutoff = &cutoff
	assert.Equal(t, int64(2), e.usage(t, m, w).Matched, "late ingest excluded by cutoff")
	w = window()
	w.To = to.Add(-time.Microsecond)
	assert.Equal(t, int64(2), e.usage(t, m, w).Matched, "to is exclusive")
}

func TestAggregateRejectsBadWindow(t *testing.T) {
	e := newEnv(t)
	m := e.create(t, meter.Definition{Key: "calls", EventType: "call", Aggregation: meter.Count})
	var vErr *validate.Error
	_, err := e.meters.Aggregate(context.Background(), e.tenant, m, meter.Window{CustomerExternalID: "c", From: to, To: from})
	require.ErrorAs(t, err, &vErr)
	_, err = e.meters.Aggregate(context.Background(), e.tenant, m, meter.Window{From: from, To: to})
	require.ErrorAs(t, err, &vErr)
}

func TestCreateValidation(t *testing.T) {
	e := newEnv(t)
	ok := meter.Definition{Key: "ok", EventType: "call", Aggregation: meter.Sum, ValueProperty: "n"}

	for name, mutate := range map[string]func(*meter.Definition){
		"bad key":              func(d *meter.Definition) { d.Key = "Bad Key" },
		"empty event type":     func(d *meter.Definition) { d.EventType = "" },
		"unknown aggregation":  func(d *meter.Definition) { d.Aggregation = "avg" },
		"sum without property": func(d *meter.Definition) { d.ValueProperty = "" },
		"count with property":  func(d *meter.Definition) { d.Aggregation = meter.Count },
		"filters not object":   func(d *meter.Definition) { d.Filters = json.RawMessage(`[1]`) },
		"filter empty list":    func(d *meter.Definition) { d.Filters = json.RawMessage(`{"a":[]}`) },
		"filter object value":  func(d *meter.Definition) { d.Filters = json.RawMessage(`{"a":{"b":1}}`) },
		"filter null value":    func(d *meter.Definition) { d.Filters = json.RawMessage(`{"a":null}`) },
		"filter nested list":   func(d *meter.Definition) { d.Filters = json.RawMessage(`{"a":[[1]]}`) },
		"too many combinations": func(d *meter.Definition) {
			ten := `[0,1,2,3,4,5,6,7,8,9]` // 10^4 combinations > 1000
			d.Filters = json.RawMessage(`{"a":` + ten + `,"b":` + ten + `,"c":` + ten + `,"d":` + ten + `}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := ok
			mutate(&d)
			_, err := e.meters.Create(context.Background(), e.tenant, d)
			var vErr *validate.Error
			require.ErrorAs(t, err, &vErr)
		})
	}

	m := e.create(t, meter.Definition{Key: "f", EventType: "call", Aggregation: meter.Count,
		Filters: json.RawMessage(`{"b":"x","a":[2.50, true]}`)})
	assert.JSONEq(t, `{"a":[2.5,true],"b":["x"]}`, string(m.Filters), "filters are stored normalized")
}

func TestKeysAreUniquePerTenant(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := meter.Definition{Key: "calls", EventType: "call", Aggregation: meter.Count}
	e.create(t, d)

	_, err := e.meters.Create(ctx, e.tenant, d)
	require.ErrorIs(t, err, meter.ErrExists)

	_, err = e.meters.Create(ctx, newTenant(t, e.pool), d)
	require.NoError(t, err, "another tenant may use the same key")

	got, err := e.meters.Get(ctx, e.tenant, "calls")
	require.NoError(t, err)
	assert.Equal(t, meter.Count, got.Aggregation)
	_, err = e.meters.Get(ctx, e.tenant, "nope")
	require.ErrorIs(t, err, meter.ErrNotFound)

	list, err := e.meters.List(ctx, e.tenant)
	require.NoError(t, err)
	assert.Len(t, list, 1)
}

// FR-MTR-04: meters never change once created, even through direct SQL.
func TestMetersAreImmutable(t *testing.T) {
	e := newEnv(t)
	e.create(t, meter.Definition{Key: "calls", EventType: "call", Aggregation: meter.Count})
	for _, stmt := range []string{`UPDATE meters SET event_type = 'x'`, `DELETE FROM meters`} {
		_, err := e.pool.Exec(context.Background(), stmt)
		var pgErr *pgconn.PgError
		if assert.ErrorAs(t, err, &pgErr, stmt) {
			assert.Equal(t, "23001", pgErr.Code, stmt)
		}
	}
	// TRUNCATE is refused too: by the no-truncate trigger, or first by
	// Postgres itself, because price_components references meters.
	_, err := e.pool.Exec(context.Background(), `TRUNCATE meters`)
	require.Error(t, err)
	var n int
	require.NoError(t, e.pool.QueryRow(context.Background(), `SELECT count(*) FROM meters`).Scan(&n))
	assert.Equal(t, 1, n)
}
