package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/aggregate"
	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/health"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/limit"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/outbox"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/platform/logging"
	"github.com/untamedbilal/metra/internal/simulate"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

// Integration tests: the full HTTP stack against a real Postgres.

func TestMain(m *testing.M) { pgtest.Main(m) }

// syncBuffer collects logs written from server goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type api struct {
	srv   *httptest.Server
	svc   *auth.Service
	logs  *syncBuffer
	agg   *aggregate.Worker
	sims  *simulate.Service
	stats *ingest.Stats
}

func newAPI(t *testing.T) *api {
	t.Helper()
	pool := pgtest.NewDB(t)
	_, err := ingest.EnsureWindow(context.Background(), pool, time.Now())
	require.NoError(t, err)
	logs := &syncBuffer{}
	svc := auth.NewService(pool)
	// Tests bill events right after sending them: no settle delay.
	invoices := invoice.NewService(pool, invoice.Options{SettleDelay: time.Microsecond})
	sims := simulate.NewService(pool, invoices, simulate.Options{SettleDelay: time.Microsecond})
	stats := ingest.NewStats(pool)
	srv := httptest.NewServer(NewHandler(Deps{
		Logger:      logging.New(logs, slog.LevelDebug),
		Auth:        svc,
		Customers:   customer.NewService(pool),
		Meters:      meter.NewService(pool),
		Events:      ingest.NewService(pool, ingest.Options{Stats: stats}),
		Plans:       plan.NewService(pool),
		Invoices:    invoices,
		Simulations: sims,
		Webhooks:    outbox.NewEndpoints(pool, false),
		Limits:      limit.NewService(pool),
		Health:      health.NewService(pool),
		DB:          pool,
	}))
	t.Cleanup(srv.Close)
	return &api{srv: srv, svc: svc, logs: logs, agg: aggregate.NewWorker(pool, aggregate.Options{OnBatch: limit.Thresholds()}), sims: sims, stats: stats}
}

func (a *api) call(t *testing.T, method, path, key, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, a.srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := a.srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out), string(raw))
	return resp.StatusCode, out
}

func keyIDs(t *testing.T, body map[string]any) []string {
	t.Helper()
	var ids []string
	for _, k := range body["data"].([]any) {
		ids = append(ids, k.(map[string]any)["id"].(string))
	}
	return ids
}

// Phase 0 acceptance (FR-AUTH-02, FR-AUTH-04, INV-7): two tenants cannot see
// or change each other's data.
func TestTenantIsolation(t *testing.T) {
	a := newAPI(t)
	ctx := context.Background()
	_, keyA, err := a.svc.CreateTenant(ctx, "Tenant A", "USD")
	require.NoError(t, err)
	_, keyB, err := a.svc.CreateTenant(ctx, "Tenant B", "EUR")
	require.NoError(t, err)

	status, created := a.call(t, http.MethodPost, "/v1/api-keys", keyB.Plain, `{"name":"b-second"}`)
	require.Equal(t, http.StatusCreated, status)
	keyB2 := created["id"].(string)

	// A lists only its own key.
	status, listA := a.call(t, http.MethodGet, "/v1/api-keys", keyA.Plain, "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, []string{keyA.ID.String()}, keyIDs(t, listA))

	// A cannot revoke B's keys, and is told "not found", not "forbidden".
	for _, id := range []string{keyB.ID.String(), keyB2} {
		status, body := a.call(t, http.MethodPost, "/v1/api-keys/"+id+"/revoke", keyA.Plain, "")
		assert.Equal(t, http.StatusNotFound, status)
		assert.Equal(t, "not_found", body["error"].(map[string]any)["code"])
	}

	// B's keys still work and B sees exactly its two keys.
	status, listB := a.call(t, http.MethodGet, "/v1/api-keys", keyB.Plain, "")
	require.Equal(t, http.StatusOK, status)
	assert.ElementsMatch(t, []string{keyB.ID.String(), keyB2}, keyIDs(t, listB))
	for _, k := range listB["data"].([]any) {
		assert.Nil(t, k.(map[string]any)["revoked_at"])
	}
}

// FR-AUTH-03: create and revoke over the API; a revoked key fails at once.
func TestRevokeOverAPI(t *testing.T) {
	a := newAPI(t)
	_, admin, err := a.svc.CreateTenant(context.Background(), "Acme", "USD")
	require.NoError(t, err)

	status, created := a.call(t, http.MethodPost, "/v1/api-keys", admin.Plain, `{"name":"ci"}`)
	require.Equal(t, http.StatusCreated, status)
	ciKey := created["key"].(string)
	ciID := created["id"].(string)

	status, _ = a.call(t, http.MethodGet, "/v1/api-keys", ciKey, "")
	require.Equal(t, http.StatusOK, status)

	status, revoked := a.call(t, http.MethodPost, "/v1/api-keys/"+ciID+"/revoke", admin.Plain, "")
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, revoked["revoked_at"])
	assert.NotContains(t, revoked, "key", "the plain key is shown only at creation")

	status, body := a.call(t, http.MethodGet, "/v1/api-keys", ciKey, "")
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "unauthenticated", body["error"].(map[string]any)["code"])

	status, again := a.call(t, http.MethodPost, "/v1/api-keys/"+ciID+"/revoke", admin.Plain, "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, revoked["revoked_at"], again["revoked_at"], "revoke is idempotent")

	status, _ = a.call(t, http.MethodGet, "/v1/api-keys", admin.Plain, "")
	assert.Equal(t, http.StatusOK, status, "other keys keep working")
}

// NFR-06: no API key reaches the logs, valid or not.
func TestKeysNeverLogged(t *testing.T) {
	a := newAPI(t)
	_, key, err := a.svc.CreateTenant(context.Background(), "Acme", "USD")
	require.NoError(t, err)
	bogus, err := auth.GenerateKey()
	require.NoError(t, err)

	_, created := a.call(t, http.MethodPost, "/v1/api-keys", key.Plain, `{"name":"ci"}`)
	a.call(t, http.MethodGet, "/v1/api-keys", key.Plain, "")
	a.call(t, http.MethodGet, "/v1/api-keys", bogus, "")

	logs := a.logs.String()
	require.Contains(t, logs, `"msg":"http request"`, "access log must be on for this test to mean anything")
	for _, secret := range []string{key.Plain, bogus, created["key"].(string)} {
		assert.NotContains(t, logs, secret)
	}
}

func TestReadyzWithDatabase(t *testing.T) {
	a := newAPI(t)
	status, body := a.call(t, http.MethodGet, "/readyz", "", "")
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "ready", body["status"])
}

// rollUp runs one aggregator pass, as the worker role would (INV-3a).
func (a *api) rollUp(t *testing.T) {
	t.Helper()
	require.NoError(t, a.agg.RunOnce(context.Background()))
}
