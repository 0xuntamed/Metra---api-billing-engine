package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Phase 4 endpoints over HTTP against a real Postgres.

// limitedVersion is a plan version with a free tier of tokens and limits.
const limitedVersion = `{
  "components": [
    {"name": "Tokens", "model": "per_unit", "meter": "tokens", "unit_price": "0.0001"}
  ],
  "limits": [
    {"meter": "tokens", "soft_limit": "800", "hard_limit": "1000"}
  ]
}`

// setupLimits creates, over the API, a tenant whose cus_1 is on a plan with
// token limits from the start of the current month, and returns its key and
// that month's start. Entitlements cover the current month (FR-LIM-01).
func setupLimits(t *testing.T, a *api) (string, time.Time) {
	t.Helper()
	key := setupPlanTenant(t, a)
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	steps := []struct{ path, body string }{
		{"/v1/plans", `{"key":"api","name":"API"}`},
		{"/v1/plans/api/versions", limitedVersion},
		{"/v1/plans/api/versions/1/publish", ""},
		{"/v1/subscriptions", `{"customer_id":"cus_1","plan":"api","version":1,"starts_at":"` + month.Format(time.RFC3339) + `"}`},
	}
	for _, s := range steps {
		status, resp := a.call(t, http.MethodPost, s.path, key, s.body)
		require.Less(t, status, 300, "%s: %v", s.path, resp)
	}
	return key, month
}

func (a *api) sendTokens(t *testing.T, key string, at time.Time, amounts ...string) {
	t.Helper()
	var events []string
	for _, n := range amounts {
		events = append(events, eventJSONFor("ev-"+at.Format(time.RFC3339Nano)+"-"+n, "cus_1", at, `{"tokens":`+n+`}`))
	}
	status, resp := a.call(t, http.MethodPost, "/v1/events", key, `{"events":[`+strings.Join(events, ",")+`]}`)
	require.Equal(t, http.StatusOK, status, resp)
}

// FR-LIM-02: limits are part of the version and come back as written.
func TestPlanLimitsOverHTTP(t *testing.T) {
	a := newAPI(t)
	key, _ := setupLimits(t, a)

	status, v := a.call(t, http.MethodGet, "/v1/plans/api/versions/1", key, "")
	require.Equal(t, http.StatusOK, status, v)
	limits := v["limits"].([]any)
	require.Len(t, limits, 1)
	l := limits[0].(map[string]any)
	assert.Equal(t, "tokens", l["meter"])
	assert.Equal(t, "800", l["soft_limit"])
	assert.Equal(t, "1000", l["hard_limit"])

	status, _ = a.call(t, http.MethodPost, "/v1/meters", key, `{"key":"users","event_type":"login","aggregation":"unique_count","value_property":"user"}`)
	require.Equal(t, http.StatusCreated, status)
	for name, body := range map[string]string{
		"unique_count meter": `{"components":[{"name":"Fee","model":"flat","amount":"1.00"}],"limits":[{"meter":"users","hard_limit":"10"}]}`,
		"unknown meter":      `{"components":[{"name":"Fee","model":"flat","amount":"1.00"}],"limits":[{"meter":"nope","hard_limit":"10"}]}`,
		"soft above hard":    `{"components":[{"name":"Fee","model":"flat","amount":"1.00"}],"limits":[{"meter":"tokens","soft_limit":"20","hard_limit":"10"}]}`,
		"no limit at all":    `{"components":[{"name":"Fee","model":"flat","amount":"1.00"}],"limits":[{"meter":"tokens"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			status, resp := a.call(t, http.MethodPost, "/v1/plans/api/versions", key, body)
			assert.Equal(t, http.StatusBadRequest, status, resp)
			assert.Equal(t, "invalid_request", errCode(resp))
		})
	}
}

// FR-LIM-01, FR-LIM-03: entitlements count events the aggregator has not
// seen yet, and the threshold alert fires once the rollups cross the limit.
func TestEntitlementsOverHTTP(t *testing.T) {
	a := newAPI(t)
	key, month := setupLimits(t, a)

	a.sendTokens(t, key, month, "300", "200")
	a.rollUp(t)
	a.sendTokens(t, key, month.Add(time.Second), "400") // not rolled up yet

	status, ent := a.call(t, http.MethodGet, "/v1/customers/cus_1/entitlements/tokens", key, "")
	require.Equal(t, http.StatusOK, status, ent)
	assert.Equal(t, "tokens", ent["meter"])
	assert.Equal(t, "sum", ent["aggregation"])
	assert.Equal(t, "900", ent["used"], "rollups plus the events past the cursor")
	assert.Equal(t, "100", ent["remaining"])
	assert.Equal(t, true, ent["soft_reached"])
	assert.Equal(t, false, ent["hard_reached"])
	assert.Equal(t, month.Format(time.RFC3339), ent["period_start"])

	a.sendTokens(t, key, month.Add(2*time.Second), "250")
	a.rollUp(t)
	status, ent = a.call(t, http.MethodGet, "/v1/customers/cus_1/entitlements/tokens", key, "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "1150", ent["used"])
	assert.Equal(t, "0", ent["remaining"], "never below zero")
	assert.Equal(t, true, ent["hard_reached"])

	for path, want := range map[string]int{
		"/v1/customers/cus_1/entitlements/nope":   http.StatusNotFound,
		"/v1/customers/cus_9/entitlements/tokens": http.StatusNotFound,
	} {
		status, resp := a.call(t, http.MethodGet, path, key, "")
		assert.Equal(t, want, status, "%s: %v", path, resp)
	}
}

// Section 11: the usage series comes from rollups, by hour or by day.
func TestUsageSeriesOverHTTP(t *testing.T) {
	a := newAPI(t)
	key, month := setupLimits(t, a)
	a.sendTokens(t, key, month.Add(10*time.Minute), "10", "20")
	a.sendTokens(t, key, month.Add(2*time.Hour), "5")
	a.rollUp(t)

	q := url.Values{
		"meter": {"tokens"},
		"from":  {month.Format(time.RFC3339)},
		"to":    {month.Add(24 * time.Hour).Format(time.RFC3339)},
	}
	status, series := a.call(t, http.MethodGet, "/v1/customers/cus_1/usage?"+q.Encode(), key, "")
	require.Equal(t, http.StatusOK, status, series)
	assert.Equal(t, "hour", series["granularity"])
	data := series["data"].([]any)
	require.Len(t, data, 2)
	first, second := data[0].(map[string]any), data[1].(map[string]any)
	assert.Equal(t, month.Format(time.RFC3339), first["start"])
	assert.Equal(t, "30", first["value"])
	assert.Equal(t, float64(2), first["events"])
	assert.Equal(t, month.Add(2*time.Hour).Format(time.RFC3339), second["start"])
	assert.Equal(t, "5", second["value"])

	q.Set("granularity", "day")
	status, series = a.call(t, http.MethodGet, "/v1/customers/cus_1/usage?"+q.Encode(), key, "")
	require.Equal(t, http.StatusOK, status, series)
	data = series["data"].([]any)
	require.Len(t, data, 1)
	assert.Equal(t, "35", data[0].(map[string]any)["value"])

	for name, mutate := range map[string]func(url.Values){
		"bad granularity": func(v url.Values) { v.Set("granularity", "minute") },
		"bad from":        func(v url.Values) { v.Set("from", "yesterday") },
		"reversed":        func(v url.Values) { v["from"], v["to"] = v["to"], v["from"] },
	} {
		t.Run(name, func(t *testing.T) {
			v := url.Values{"meter": {"tokens"}, "from": q["from"], "to": q["to"]}
			mutate(v)
			status, resp := a.call(t, http.MethodGet, "/v1/customers/cus_1/usage?"+v.Encode(), key, "")
			assert.Equal(t, http.StatusBadRequest, status, resp)
		})
	}
}

// FR-WHK-01: endpoints are created, listed and disabled; the signing secret
// is shown once; https is required outside local development.
func TestWebhookEndpointsOverHTTP(t *testing.T) {
	a := newAPI(t)
	_, key, err := a.svc.CreateTenant(context.Background(), "Acme", "USD")
	require.NoError(t, err)

	status, ep := a.call(t, http.MethodPost, "/v1/webhooks/endpoints", key.Plain,
		`{"url":"https://hooks.example.com/metra","events":["invoice.finalized","threshold.reached"]}`)
	require.Equal(t, http.StatusCreated, status, ep)
	secret, _ := ep["secret"].(string)
	assert.True(t, strings.HasPrefix(secret, "whsec_"), "the secret is returned at creation")
	assert.Nil(t, ep["disabled_at"])
	id := ep["id"].(string)

	status, list := a.call(t, http.MethodGet, "/v1/webhooks/endpoints", key.Plain, "")
	require.Equal(t, http.StatusOK, status)
	require.Len(t, list["data"], 1)
	listed := list["data"].([]any)[0].(map[string]any)
	assert.Equal(t, id, listed["id"])
	assert.NotContains(t, listed, "secret", "the secret is never shown again")
	assert.Equal(t, []any{"invoice.finalized", "threshold.reached"}, listed["events"])

	status, disabled := a.call(t, http.MethodPost, "/v1/webhooks/endpoints/"+id+"/disable", key.Plain, "")
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, disabled["disabled_at"])
	assert.NotContains(t, disabled, "secret")
	status, again := a.call(t, http.MethodPost, "/v1/webhooks/endpoints/"+id+"/disable", key.Plain, "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, disabled["disabled_at"], again["disabled_at"], "disable is idempotent")

	for name, body := range map[string]string{
		"plain http":    `{"url":"http://hooks.example.com/metra","events":["invoice.finalized"]}`,
		"userinfo":      `{"url":"https://user@hooks.example.com/","events":["invoice.finalized"]}`,
		"relative":      `{"url":"/hooks","events":["invoice.finalized"]}`,
		"no events":     `{"url":"https://hooks.example.com/","events":[]}`,
		"unknown event": `{"url":"https://hooks.example.com/","events":["invoice.paid"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			status, resp := a.call(t, http.MethodPost, "/v1/webhooks/endpoints", key.Plain, body)
			assert.Equal(t, http.StatusBadRequest, status, resp)
			assert.Equal(t, "invalid_request", errCode(resp))
		})
	}

	status, _ = a.call(t, http.MethodPost, "/v1/webhooks/endpoints/not-a-uuid/disable", key.Plain, "")
	assert.Equal(t, http.StatusNotFound, status)
}

// INV-7: webhook endpoints, entitlements and usage are per tenant.
func TestPhase4TenantIsolation(t *testing.T) {
	a := newAPI(t)
	keyA, month := setupLimits(t, a)
	a.sendTokens(t, keyA, month, "300")
	a.rollUp(t)
	status, ep := a.call(t, http.MethodPost, "/v1/webhooks/endpoints", keyA,
		`{"url":"https://a.example.com/","events":["invoice.finalized"]}`)
	require.Equal(t, http.StatusCreated, status)

	// Tenant B has the same meter and customer keys and no usage.
	keyB := setupPlanTenant(t, a)

	status, list := a.call(t, http.MethodGet, "/v1/webhooks/endpoints", keyB, "")
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, list["data"])
	status, resp := a.call(t, http.MethodPost, "/v1/webhooks/endpoints/"+ep["id"].(string)+"/disable", keyB, "")
	assert.Equal(t, http.StatusNotFound, status, resp)

	status, ent := a.call(t, http.MethodGet, "/v1/customers/cus_1/entitlements/tokens", keyB, "")
	require.Equal(t, http.StatusOK, status, ent)
	assert.Equal(t, "0", ent["used"])
	assert.Nil(t, ent["hard_limit"], "B's customer has no plan")

	q := url.Values{"meter": {"tokens"}, "from": {month.Format(time.RFC3339)}, "to": {month.Add(time.Hour).Format(time.RFC3339)}}
	status, series := a.call(t, http.MethodGet, "/v1/customers/cus_1/usage?"+q.Encode(), keyB, "")
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, series["data"])

	// A's endpoint is still active.
	status, list = a.call(t, http.MethodGet, "/v1/webhooks/endpoints", keyA, "")
	require.Equal(t, http.StatusOK, status)
	assert.Nil(t, list["data"].([]any)[0].(map[string]any)["disabled_at"])
}
