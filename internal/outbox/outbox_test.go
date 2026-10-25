package outbox_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/outbox"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

var ctx = context.Background()

type env struct {
	pool      *pgxpool.Pool
	tenant    uuid.UUID
	endpoints *outbox.Endpoints
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := pgtest.NewDB(t)
	tn, _, err := auth.NewService(pool).CreateTenant(ctx, "T", "USD")
	require.NoError(t, err)
	return &env{pool: pool, tenant: tn.ID, endpoints: outbox.NewEndpoints(pool, true)}
}

func (e *env) enqueue(t *testing.T, eventType string, data any) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		var err error
		id, err = outbox.Enqueue(ctx, tx, e.tenant, eventType, data)
		return err
	}))
	return id
}

// receiver is a webhook endpoint that answers with the given statuses in
// order and records every request.
type receiver struct {
	srv      *httptest.Server
	mu       sync.Mutex
	statuses []int
	got      []*http.Request
	bodies   [][]byte
}

func newReceiver(t *testing.T, statuses ...int) *receiver {
	t.Helper()
	r := &receiver{statuses: statuses}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		defer r.mu.Unlock()
		status := http.StatusOK
		if n := len(r.got); n < len(r.statuses) {
			status = r.statuses[n]
		}
		r.got = append(r.got, req)
		r.bodies = append(r.bodies, body)
		w.WriteHeader(status)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func noWait(int) time.Duration { return 0 }

func dispatcher(e *env, opts outbox.DispatcherOptions) *outbox.Dispatcher {
	opts.Client = outbox.SafeClient(true, 5*time.Second) // the receiver is on 127.0.0.1
	if opts.Backoff == nil {
		opts.Backoff = noWait
	}
	opts.Lease = time.Second
	return outbox.NewDispatcher(e.pool, opts)
}

// Phase 4 acceptance (FR-WHK-03, FR-WHK-04): a receiver that answers 500
// twice and then 200 gets the message, with the same message ID each time,
// and every request is signed.
func TestRetriesUntilDelivered(t *testing.T) {
	e := newEnv(t)
	rcv := newReceiver(t, 500, 500, 200)
	ep, err := e.endpoints.Create(ctx, e.tenant, rcv.srv.URL+"/hooks", []string{outbox.EventInvoiceFinalized})
	require.NoError(t, err)
	msgID := e.enqueue(t, outbox.EventInvoiceFinalized, map[string]any{"invoice_id": "inv_1"})

	d := dispatcher(e, outbox.DispatcherOptions{})
	for range 3 {
		n, err := d.RunOnce(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, n)
	}
	n, err := d.RunOnce(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "delivered: nothing left to send")

	require.Len(t, rcv.got, 3)
	for i, req := range rcv.got {
		assert.Equal(t, msgID.String(), req.Header.Get(outbox.HeaderMessageID), "attempt %d: same ID, so the receiver can deduplicate", i)
		assert.Equal(t, outbox.EventInvoiceFinalized, req.Header.Get(outbox.HeaderEventType))
		assert.True(t, outbox.Verify(ep.Secret, req.Header.Get(outbox.HeaderTimestamp), req.Header.Get(outbox.HeaderSignature),
			rcv.bodies[i], time.Now(), 5*time.Minute), "attempt %d: signature verifies", i)
		assert.False(t, outbox.Verify("whsec_wrong", req.Header.Get(outbox.HeaderTimestamp), req.Header.Get(outbox.HeaderSignature),
			rcv.bodies[i], time.Now(), 5*time.Minute))
		assert.Equal(t, string(rcv.bodies[0]), string(rcv.bodies[i]), "the body is byte-identical on every attempt")
	}
	assert.Contains(t, string(rcv.bodies[0]), `"invoice_id":"inv_1"`)
	assert.Contains(t, string(rcv.bodies[0]), `"id":"`+msgID.String()+`"`)

	var attempts int
	var delivered *time.Time
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT attempts, delivered_at FROM webhook_deliveries WHERE message_id = $1`, msgID).Scan(&attempts, &delivered))
	assert.Equal(t, 3, attempts)
	assert.NotNil(t, delivered)
}

func TestGivesUpAfterMaxAttempts(t *testing.T) {
	e := newEnv(t)
	rcv := newReceiver(t, 500, 500, 500, 500)
	_, err := e.endpoints.Create(ctx, e.tenant, rcv.srv.URL, []string{outbox.EventInvoiceVoided})
	require.NoError(t, err)
	msgID := e.enqueue(t, outbox.EventInvoiceVoided, map[string]any{})

	d := dispatcher(e, outbox.DispatcherOptions{MaxAttempts: 3})
	for range 4 {
		_, err := d.RunOnce(ctx)
		require.NoError(t, err)
	}
	assert.Len(t, rcv.got, 3)
	var failed *time.Time
	var status *int32
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT failed_at, last_status FROM webhook_deliveries WHERE message_id = $1`, msgID).Scan(&failed, &status))
	assert.NotNil(t, failed)
	require.NotNil(t, status)
	assert.Equal(t, int32(500), *status)
}

// Disabling an endpoint also stops its pending retries: the tenant turned
// it off, so nothing more goes to that URL.
func TestDisabledEndpointGetsNoRetries(t *testing.T) {
	e := newEnv(t)
	rcv := newReceiver(t, 500)
	ep, err := e.endpoints.Create(ctx, e.tenant, rcv.srv.URL, []string{outbox.EventInvoiceFinalized})
	require.NoError(t, err)
	e.enqueue(t, outbox.EventInvoiceFinalized, map[string]any{})

	d := dispatcher(e, outbox.DispatcherOptions{})
	n, err := d.RunOnce(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n, "the first attempt fails")

	_, err = e.endpoints.Disable(ctx, e.tenant, ep.ID)
	require.NoError(t, err)
	n, err = d.RunOnce(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "no retry to a disabled endpoint")
	assert.Len(t, rcv.got, 1)
}

// Backoff: a failed delivery is not retried before its next attempt time.
func TestBackoffDelaysRetry(t *testing.T) {
	e := newEnv(t)
	rcv := newReceiver(t, 503)
	_, err := e.endpoints.Create(ctx, e.tenant, rcv.srv.URL, []string{outbox.EventInvoiceFinalized})
	require.NoError(t, err)
	e.enqueue(t, outbox.EventInvoiceFinalized, map[string]any{})

	d := dispatcher(e, outbox.DispatcherOptions{Backoff: func(int) time.Duration { return time.Hour }})
	_, err = d.RunOnce(ctx)
	require.NoError(t, err)
	n, err := d.RunOnce(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "not due for an hour")
	assert.Len(t, rcv.got, 1)
}

func TestDefaultBackoffGrowsAndCaps(t *testing.T) {
	assert.InDelta(t, float64(10*time.Second), float64(outbox.DefaultBackoff(1)), float64(2*time.Second))
	assert.InDelta(t, float64(20*time.Second), float64(outbox.DefaultBackoff(2)), float64(4*time.Second))
	assert.LessOrEqual(t, outbox.DefaultBackoff(30), time.Duration(float64(6*time.Hour)*1.2))
	assert.GreaterOrEqual(t, outbox.DefaultBackoff(30), time.Duration(float64(6*time.Hour)*0.8))
}

// FR-WHK-02: a message exists only if its transaction commits.
func TestEnqueueIsTransactional(t *testing.T) {
	e := newEnv(t)
	_, err := e.endpoints.Create(ctx, e.tenant, "http://example.invalid/hook", []string{outbox.EventInvoiceFinalized})
	require.NoError(t, err)

	tx, err := e.pool.Begin(ctx)
	require.NoError(t, err)
	_, err = outbox.Enqueue(ctx, tx, e.tenant, outbox.EventInvoiceFinalized, map[string]any{})
	require.NoError(t, err)
	require.NoError(t, tx.Rollback(ctx))

	var messages, deliveries int
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT count(*) FROM outbox_messages`).Scan(&messages))
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries`).Scan(&deliveries))
	assert.Zero(t, messages)
	assert.Zero(t, deliveries)
}

// Deliveries go only to enabled endpoints subscribed to the event type.
func TestFanOut(t *testing.T) {
	e := newEnv(t)
	all, err := e.endpoints.Create(ctx, e.tenant, "https://a.example/hook", outbox.EventTypes)
	require.NoError(t, err)
	_, err = e.endpoints.Create(ctx, e.tenant, "https://b.example/hook", []string{outbox.EventInvoiceVoided})
	require.NoError(t, err)
	off, err := e.endpoints.Create(ctx, e.tenant, "https://c.example/hook", outbox.EventTypes)
	require.NoError(t, err)
	_, err = e.endpoints.Disable(ctx, e.tenant, off.ID)
	require.NoError(t, err)

	other, _, err := auth.NewService(e.pool).CreateTenant(ctx, "Other", "USD")
	require.NoError(t, err)
	_, err = e.endpoints.Create(ctx, other.ID, "https://d.example/hook", outbox.EventTypes)
	require.NoError(t, err)

	e.enqueue(t, outbox.EventInvoiceFinalized, map[string]any{})
	var endpoints []uuid.UUID
	rows, err := e.pool.Query(ctx, `SELECT endpoint_id FROM webhook_deliveries`)
	require.NoError(t, err)
	for rows.Next() {
		var id uuid.UUID
		require.NoError(t, rows.Scan(&id))
		endpoints = append(endpoints, id)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []uuid.UUID{all.ID}, endpoints, "not the voided-only, the disabled, or another tenant's endpoint")
}

func TestEndpointValidation(t *testing.T) {
	e := newEnv(t)
	strict := outbox.NewEndpoints(e.pool, false)
	for name, c := range map[string]struct {
		url    string
		events []string
	}{
		"http":          {"http://hooks.example.com/x", outbox.EventTypes},
		"relative":      {"/hooks", outbox.EventTypes},
		"credentials":   {"https://user:pw@hooks.example.com", outbox.EventTypes},
		"no events":     {"https://hooks.example.com", nil},
		"unknown event": {"https://hooks.example.com", []string{"invoice.paid"}},
		"too long":      {"https://hooks.example.com/" + strings.Repeat("a", 2048), outbox.EventTypes},
	} {
		_, err := strict.Create(ctx, e.tenant, c.url, c.events)
		var vErr *validate.Error
		assert.ErrorAs(t, err, &vErr, name)
	}

	ep, err := strict.Create(ctx, e.tenant, "https://hooks.example.com/metra", []string{outbox.EventThresholdReached, outbox.EventThresholdReached})
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(ep.Secret, "whsec_"))
	assert.Equal(t, []string{outbox.EventThresholdReached}, ep.Events)
	list, err := strict.List(ctx, e.tenant)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Empty(t, list[0].Secret, "the secret is shown once")
}

// Decision 8: tenant-supplied URLs cannot reach internal addresses.
func TestSafeClientBlocksPrivateAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()

	for _, target := range []string{srv.URL, "http://10.0.0.1:9", "http://169.254.169.254/latest/meta-data", "http://[::1]:9"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		require.NoError(t, err)
		resp, err := outbox.SafeClient(false, 2*time.Second).Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		require.Error(t, err, target)
		assert.Contains(t, err.Error(), "blocked address", target)
	}
}
