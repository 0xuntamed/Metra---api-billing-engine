package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Phase 2 endpoints over HTTP against a real Postgres.

const workedExampleVersion = `{
  "minimum_commit": "100.00",
  "components": [
    {"name": "Platform fee", "model": "flat", "amount": "49.00"},
    {"name": "Tokens", "model": "graduated", "meter": "tokens", "included": 1000000,
     "tiers": [
       {"up_to": "5000000", "unit_price": "0.0020"},
       {"up_to": "20000000", "unit_price": "0.0015"},
       {"up_to": null, "unit_price": "0.0010"}
     ]}
  ]
}`

func setupPlanTenant(t *testing.T, a *api) string {
	t.Helper()
	_, key, err := a.svc.CreateTenant(context.Background(), "Acme", "USD")
	require.NoError(t, err)
	status, _ := a.call(t, http.MethodPost, "/v1/meters", key.Plain, `{"key":"tokens","event_type":"llm.completion","aggregation":"sum","value_property":"tokens"}`)
	require.Equal(t, http.StatusCreated, status)
	status, _ = a.call(t, http.MethodPost, "/v1/customers", key.Plain, `{"external_id":"cus_1"}`)
	require.Equal(t, http.StatusCreated, status)
	return key.Plain
}

func TestPlansOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupPlanTenant(t, a)

	status, p := a.call(t, http.MethodPost, "/v1/plans", key, `{"key":"pro","name":"Pro"}`)
	require.Equal(t, http.StatusCreated, status)
	assert.Equal(t, "pro", p["key"])
	status, _ = a.call(t, http.MethodPost, "/v1/plans", key, `{"key":"pro","name":"Pro"}`)
	assert.Equal(t, http.StatusConflict, status)

	status, v := a.call(t, http.MethodPost, "/v1/plans/pro/versions", key, workedExampleVersion)
	require.Equal(t, http.StatusCreated, status, v)
	assert.Equal(t, float64(1), v["version"])
	assert.Equal(t, "draft", v["status"])
	assert.Equal(t, "100", v["minimum_commit"], "decimals go out as normalized strings")
	tok := v["components"].([]any)[1].(map[string]any)
	assert.Equal(t, "tokens", tok["meter"])
	assert.Equal(t, "1000000", tok["included"], "a JSON number came in, a decimal string goes out")
	assert.Equal(t, "0.002", tok["tiers"].([]any)[0].(map[string]any)["unit_price"])
	assert.Nil(t, tok["tiers"].([]any)[2].(map[string]any)["up_to"])

	status, pub := a.call(t, http.MethodPost, "/v1/plans/pro/versions/1/publish", key, "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "published", pub["status"])
	status, again := a.call(t, http.MethodPost, "/v1/plans/pro/versions/1/publish", key, "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, pub["published_at"], again["published_at"], "publish is idempotent")

	status, got := a.call(t, http.MethodGet, "/v1/plans/pro", key, "")
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, got["versions"], 1)
	status, _ = a.call(t, http.MethodGet, "/v1/plans/pro/versions/1", key, "")
	assert.Equal(t, http.StatusOK, status)
	status, _ = a.call(t, http.MethodGet, "/v1/plans/pro/versions/x", key, "")
	assert.Equal(t, http.StatusNotFound, status)
}

func TestVersionValidationOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupPlanTenant(t, a)
	a.call(t, http.MethodPost, "/v1/plans", key, `{"key":"pro","name":"Pro"}`)

	for body, field := range map[string]string{
		`{"components":[]}`: "components",
		`{"components":[{"name":"T","model":"graduated","meter":"tokens","tiers":[{"up_to":"10","unit_price":"1"}]}]}`: "components[0].tiers[0].up_to",
		`{"components":[{"name":"T","model":"per_unit","meter":"nope","unit_price":"1"}]}`:                             "components[0].meter",
		`{"components":[{"name":"F","model":"flat","amount":"-5"}]}`:                                                   "components[0].amount",
	} {
		status, resp := a.call(t, http.MethodPost, "/v1/plans/pro/versions", key, body)
		assert.Equal(t, http.StatusBadRequest, status, body)
		assert.Equal(t, field, resp["error"].(map[string]any)["details"].(map[string]any)["field"], body)
	}
	status, _ := a.call(t, http.MethodPost, "/v1/plans/pro/versions", key, `{"components":[{"name":"F","model":"flat","amount":1.5e400}]}`)
	assert.Equal(t, http.StatusBadRequest, status)
}

func TestSubscriptionsOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupPlanTenant(t, a)
	for _, plan := range []string{"basic", "pro"} {
		a.call(t, http.MethodPost, "/v1/plans", key, fmt.Sprintf(`{"key":%q,"name":%q}`, plan, plan))
		a.call(t, http.MethodPost, "/v1/plans/"+plan+"/versions", key, workedExampleVersion)
	}
	a.call(t, http.MethodPost, "/v1/plans/basic/versions/1/publish", key, "")

	status, resp := a.call(t, http.MethodPost, "/v1/subscriptions", key, `{"customer_id":"cus_1","plan":"pro","version":1,"starts_at":"2026-10-01T00:00:00Z"}`)
	assert.Equal(t, http.StatusConflict, status, "pro v1 is a draft")
	assert.Contains(t, resp["error"].(map[string]any)["message"], "draft")

	status, sub := a.call(t, http.MethodPost, "/v1/subscriptions", key, `{"customer_id":"cus_1","plan":"basic","version":1,"starts_at":"2026-10-01T00:00:00Z"}`)
	require.Equal(t, http.StatusCreated, status, sub)
	assert.Nil(t, sub["ends_at"])
	id := sub["id"].(string)

	status, _ = a.call(t, http.MethodPost, "/v1/subscriptions", key, `{"customer_id":"cus_1","plan":"basic","version":1,"starts_at":"2026-12-01T00:00:00Z"}`)
	assert.Equal(t, http.StatusConflict, status, "overlap (FR-PLN-06)")
	status, resp = a.call(t, http.MethodPost, "/v1/subscriptions", key, `{"customer_id":"nobody","plan":"basic","version":1,"starts_at":"2026-10-01T00:00:00Z"}`)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Contains(t, resp["error"].(map[string]any)["message"], "nobody")
	status, _ = a.call(t, http.MethodPost, "/v1/subscriptions", key, `{"customer_id":"cus_1","plan":"basic","version":1}`)
	assert.Equal(t, http.StatusBadRequest, status, "starts_at is required")

	a.call(t, http.MethodPost, "/v1/plans/pro/versions/1/publish", key, "")
	status, changed := a.call(t, http.MethodPost, "/v1/subscriptions/"+id+"/change", key, `{"plan":"pro","version":1,"at":"2026-10-11T00:00:00Z"}`)
	require.Equal(t, http.StatusOK, status, changed)
	assert.Equal(t, "pro", changed["plan"])
	assert.Equal(t, "2026-10-11T00:00:00Z", changed["starts_at"])

	status, _ = a.call(t, http.MethodPost, "/v1/subscriptions/"+id+"/end", key, `{"ends_at":"2026-12-01T00:00:00Z"}`)
	assert.Equal(t, http.StatusConflict, status, "already ended by the change")

	status, list := a.call(t, http.MethodGet, "/v1/customers/cus_1/subscriptions", key, "")
	require.Equal(t, http.StatusOK, status)
	subs := list["data"].([]any)
	require.Len(t, subs, 2)
	assert.Equal(t, "2026-10-11T00:00:00Z", subs[0].(map[string]any)["ends_at"])

	// FR-AUTH-02: another tenant sees none of it.
	_, other, err := a.svc.CreateTenant(context.Background(), "Other", "EUR")
	require.NoError(t, err)
	status, _ = a.call(t, http.MethodGet, "/v1/plans/pro", other.Plain, "")
	assert.Equal(t, http.StatusNotFound, status)
	status, _ = a.call(t, http.MethodPost, "/v1/subscriptions/"+id+"/end", other.Plain, `{"ends_at":"2026-12-01T00:00:00Z"}`)
	assert.Equal(t, http.StatusNotFound, status)
	_, list = a.call(t, http.MethodGet, "/v1/customers/cus_1/subscriptions", other.Plain, "")
	assert.Empty(t, list["data"])
}
