package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Phase 5 endpoints over HTTP against a real Postgres.

// candidateVersion reprices the worked example: a higher fee and volume
// tokens, no commit.
const candidateVersion = `{
  "components": [
    {"name": "Platform fee", "model": "flat", "amount": "59.00"},
    {"name": "Tokens", "model": "volume", "meter": "tokens", "included": 1000000,
     "tiers": [
       {"up_to": "5000000", "unit_price": "0.0020"},
       {"up_to": "20000000", "unit_price": "0.0015"},
       {"up_to": null, "unit_price": "0.0010"}
     ]}
  ]
}`

// runSimulations runs the worker's simulation runner until nothing is due.
func (a *api) runSimulations(t *testing.T) {
	t.Helper()
	for {
		ran, err := a.sims.RunOnce(context.Background())
		require.NoError(t, err)
		if !ran {
			return
		}
	}
}

// FR-SIM-01..03: queue a simulation, let the worker run it, read it.
func TestSimulationsOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupBilling(t, a) // cus_1 on pro v1, 9M September tokens
	status, resp := a.call(t, http.MethodPost, "/v1/plans/pro/versions", key, candidateVersion)
	require.Equal(t, http.StatusCreated, status, resp)

	status, sim := a.call(t, http.MethodPost, "/v1/simulations", key, `{"period":"2026-09","plan":"pro","version":2}`)
	require.Equal(t, http.StatusAccepted, status, sim)
	assert.Equal(t, "queued", sim["status"])
	assert.Equal(t, "2026-09", sim["period"])
	assert.Equal(t, "USD", sim["currency"])
	assert.Nil(t, sim["customer_ids"], "all customers")
	assert.Nil(t, sim["change_minor"], "no totals until it succeeds")
	id := sim["id"].(string)

	a.runSimulations(t)
	status, got := a.call(t, http.MethodGet, "/v1/simulations/"+id, key, "")
	require.Equal(t, http.StatusOK, status, got)
	assert.Equal(t, "succeeded", got["status"])
	// v1: 4,900 + 1,450,000 (8.3). v2: 5,900 + 1,200,000 (8.4).
	assert.EqualValues(t, 1_454_900, got["current_total_minor"])
	assert.EqualValues(t, 1_205_900, got["simulated_total_minor"])
	assert.EqualValues(t, -249_000, got["change_minor"])
	assert.EqualValues(t, 1, got["customers"])
	results := got["results"].([]any)
	require.Len(t, results, 1)
	r := results[0].(map[string]any)
	assert.Equal(t, "cus_1", r["customer_id"])
	assert.Equal(t, "draft", r["basis"])
	assert.Nil(t, r["invoice_id"])
	assert.EqualValues(t, -249_000, r["diff_minor"])
	assert.Nil(t, got["next_cursor"])

	status, list := a.call(t, http.MethodGet, "/v1/simulations", key, "")
	require.Equal(t, http.StatusOK, status, list)
	data := list["data"].([]any)
	require.Len(t, data, 1)
	assert.Equal(t, id, data[0].(map[string]any)["id"])
}

// Results page by customer ID.
func TestSimulationResultsPaging(t *testing.T) {
	a := newAPI(t)
	key := setupBilling(t, a)
	for _, c := range []string{"cus_2", "cus_3"} {
		for _, s := range []struct{ path, body string }{
			{"/v1/customers", `{"external_id":"` + c + `"}`},
			{"/v1/subscriptions", `{"customer_id":"` + c + `","plan":"pro","version":1,"starts_at":"2026-09-01T00:00:00Z"}`},
		} {
			status, resp := a.call(t, http.MethodPost, s.path, key, s.body)
			require.Less(t, status, 300, "%s: %v", s.path, resp)
		}
	}
	status, sim := a.call(t, http.MethodPost, "/v1/simulations", key, `{"period":"2026-09","plan":"pro","version":1}`)
	require.Equal(t, http.StatusAccepted, status, sim)
	a.runSimulations(t)

	var ids []string
	path := "/v1/simulations/" + sim["id"].(string) + "?limit=2"
	for range 3 {
		status, page := a.call(t, http.MethodGet, path, key, "")
		require.Equal(t, http.StatusOK, status, page)
		for _, r := range page["results"].([]any) {
			ids = append(ids, r.(map[string]any)["customer_id"].(string))
		}
		next, _ := page["next_cursor"].(string)
		if next == "" {
			break
		}
		path = "/v1/simulations/" + sim["id"].(string) + "?limit=2&cursor=" + next
	}
	assert.Equal(t, []string{"cus_1", "cus_2", "cus_3"}, ids)
}

func TestSimulationErrorsOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupBilling(t, a)
	for name, c := range map[string]struct {
		method, path, body string
		status             int
		code               string
	}{
		"bad period":       {http.MethodPost, "/v1/simulations", `{"period":"September","plan":"pro","version":1}`, http.StatusBadRequest, "invalid_request"},
		"future period":    {http.MethodPost, "/v1/simulations", `{"period":"2099-01","plan":"pro","version":1}`, http.StatusBadRequest, "invalid_request"},
		"unknown customer": {http.MethodPost, "/v1/simulations", `{"period":"2026-09","plan":"pro","version":1,"customer_ids":["cus_9"]}`, http.StatusBadRequest, "invalid_request"},
		"empty customers":  {http.MethodPost, "/v1/simulations", `{"period":"2026-09","plan":"pro","version":1,"customer_ids":[]}`, http.StatusBadRequest, "invalid_request"},
		"unknown plan":     {http.MethodPost, "/v1/simulations", `{"period":"2026-09","plan":"gold","version":1}`, http.StatusNotFound, "not_found"},
		"unknown version":  {http.MethodPost, "/v1/simulations", `{"period":"2026-09","plan":"pro","version":7}`, http.StatusNotFound, "not_found"},
		"unknown field":    {http.MethodPost, "/v1/simulations", `{"period":"2026-09","plan":"pro","version":1,"dry_run":true}`, http.StatusBadRequest, "invalid_request"},
		"unknown id":       {http.MethodGet, "/v1/simulations/0193a6f5-0000-7000-8000-000000000000", "", http.StatusNotFound, "not_found"},
		"not an id":        {http.MethodGet, "/v1/simulations/abc", "", http.StatusNotFound, "not_found"},
		"bad limit":        {http.MethodGet, "/v1/simulations?limit=0", "", http.StatusBadRequest, "invalid_request"},
		"bad cursor":       {http.MethodGet, "/v1/simulations?cursor=xyz", "", http.StatusBadRequest, "invalid_request"},
	} {
		t.Run(name, func(t *testing.T) {
			status, resp := a.call(t, c.method, c.path, key, c.body)
			assert.Equal(t, c.status, status, resp)
			assert.Equal(t, c.code, errCode(resp))
		})
	}
}

func TestCustomerAndPlanListsOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupBilling(t, a)
	for i := 2; i <= 5; i++ {
		status, _ := a.call(t, http.MethodPost, "/v1/customers", key, fmt.Sprintf(`{"external_id":"cus_%d","name":"Customer %d"}`, i, i))
		require.Equal(t, http.StatusCreated, status)
	}

	var ids []string
	path := "/v1/customers?limit=2"
	for {
		status, page := a.call(t, http.MethodGet, path, key, "")
		require.Equal(t, http.StatusOK, status, page)
		for _, c := range page["data"].([]any) {
			ids = append(ids, c.(map[string]any)["external_id"].(string))
		}
		next, _ := page["next_cursor"].(string)
		if next == "" {
			break
		}
		path = "/v1/customers?limit=2&cursor=" + next
	}
	assert.Equal(t, []string{"cus_1", "cus_2", "cus_3", "cus_4", "cus_5"}, ids)

	status, resp := a.call(t, http.MethodPost, "/v1/plans/pro/versions", key, candidateVersion)
	require.Equal(t, http.StatusCreated, status, resp)
	status, plans := a.call(t, http.MethodGet, "/v1/plans", key, "")
	require.Equal(t, http.StatusOK, status, plans)
	data := plans["data"].([]any)
	require.Len(t, data, 1)
	pro := data[0].(map[string]any)
	assert.Equal(t, "pro", pro["key"])
	versions := pro["versions"].([]any)
	require.Len(t, versions, 2)
	assert.Equal(t, "published", versions[0].(map[string]any)["status"])
	assert.Equal(t, "draft", versions[1].(map[string]any)["status"])
}

// FR-UI-02: the live preview prices with the rating library: the worked
// examples of section 8.3 and 8.4.
func TestPricePreviewOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupPlanTenant(t, a) // tokens meter

	preview := func(model string) map[string]any {
		body := fmt.Sprintf(`{
		  "minimum_commit": "100.00",
		  "components": [
		    {"name": "Platform fee", "model": "flat", "amount": "49.00"},
		    {"name": "Tokens", "model": %q, "meter": "tokens", "included": 1000000,
		     "tiers": [{"up_to": "5000000", "unit_price": "0.0020"}, {"up_to": "20000000", "unit_price": "0.0015"}, {"up_to": null, "unit_price": "0.0010"}]}
		  ],
		  "usage": {"tokens": "9000000"}
		}`, model)
		status, resp := a.call(t, http.MethodPost, "/v1/price-preview", key, body)
		require.Equal(t, http.StatusOK, status, resp)
		return resp
	}

	got := preview("graduated")
	assert.Equal(t, "USD", got["currency"])
	assert.EqualValues(t, 4_900+1_450_000, got["total_minor"])
	lines := got["lines"].([]any)
	require.Len(t, lines, 2)
	tokens := lines[1].(map[string]any)
	assert.Equal(t, "2", tokens["component_id"])
	assert.Equal(t, "tokens", tokens["meter_key"])
	assert.Equal(t, "9000000", tokens["quantity"])
	assert.EqualValues(t, 1_450_000, tokens["amount_minor"])
	assert.NotEmpty(t, tokens["steps"], "explain steps, as on invoice lines")

	assert.EqualValues(t, 4_900+1_200_000, preview("volume")["total_minor"])

	// No usage: the commit tops the usage lines up.
	status, low := a.call(t, http.MethodPost, "/v1/price-preview", key,
		`{"minimum_commit":"100.00","components":[{"name":"Tokens","model":"per_unit","meter":"tokens","unit_price":"0.01"}]}`)
	require.Equal(t, http.StatusOK, status, low)
	assert.EqualValues(t, 10_000, low["total_minor"])
	assert.Len(t, low["lines"].([]any), 2)

	for name, body := range map[string]string{
		"invalid component": `{"components":[{"name":"Tokens","model":"graduated","meter":"tokens"}]}`,
		"unknown meter":     `{"components":[{"name":"Calls","model":"per_unit","meter":"calls","unit_price":"0.01"}]}`,
		"unpriced meter":    `{"components":[{"name":"Fee","model":"flat","amount":"1.00"}],"usage":{"tokens":"5"}}`,
		"negative usage":    `{"components":[{"name":"Tokens","model":"per_unit","meter":"tokens","unit_price":"0.01"}],"usage":{"tokens":"-1"}}`,
		"too many places":   `{"components":[{"name":"Tokens","model":"per_unit","meter":"tokens","unit_price":"0.01"}],"usage":{"tokens":"0.0000000000001"}}`,
		"too large":         `{"components":[{"name":"Tokens","model":"per_unit","meter":"tokens","unit_price":"999999999999999"}],"usage":{"tokens":"999999999999999"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			status, resp := a.call(t, http.MethodPost, "/v1/price-preview", key, body)
			assert.Equal(t, http.StatusBadRequest, status, resp)
			assert.Equal(t, "invalid_request", errCode(resp))
		})
	}
}

// FR-AUTH-04: Phase 5 reads are tenant scoped.
func TestPhase5TenantIsolation(t *testing.T) {
	a := newAPI(t)
	key := setupBilling(t, a)
	status, sim := a.call(t, http.MethodPost, "/v1/simulations", key, `{"period":"2026-09","plan":"pro","version":1}`)
	require.Equal(t, http.StatusAccepted, status, sim)

	other := setupPlanTenant(t, a)
	status, resp := a.call(t, http.MethodGet, "/v1/simulations/"+sim["id"].(string), other, "")
	assert.Equal(t, http.StatusNotFound, status, resp)
	status, list := a.call(t, http.MethodGet, "/v1/simulations", other, "")
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, list["data"])
	status, plans := a.call(t, http.MethodGet, "/v1/plans", other, "")
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, plans["data"])
	status, customers := a.call(t, http.MethodGet, "/v1/customers", other, "")
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, customers["data"], 1, "only its own cus_1")
	status, resp = a.call(t, http.MethodPost, "/v1/simulations", other, `{"period":"2026-09","plan":"pro","version":1}`)
	assert.Equal(t, http.StatusNotFound, status, resp)
}
