package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/ingest"
)

// Phase 1 endpoints over HTTP against a real Postgres.

func eventJSONFor(id, customer string, at time.Time, props string) string {
	return fmt.Sprintf(`{"event_id":%q,"customer_id":%q,"event_type":"llm.completion","occurred_at":%q,"properties":%s}`,
		id, customer, at.UTC().Format(time.RFC3339Nano), props)
}

func resultStatuses(t *testing.T, body map[string]any) []string {
	t.Helper()
	var out []string
	for _, r := range body["results"].([]any) {
		out = append(out, r.(map[string]any)["status"].(string))
	}
	return out
}

func errCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

// FR-ING-03, FR-ING-05 end to end.
func TestIngestOverHTTP(t *testing.T) {
	a := newAPI(t)
	_, key, err := a.svc.CreateTenant(context.Background(), "Acme", "USD")
	require.NoError(t, err)
	at := time.Now().Add(-time.Hour)

	body := fmt.Sprintf(`{"events":[%s,%s,{"event_id":"bad"}]}`,
		eventJSONFor("e1", "cus_1", at, `{"tokens":1}`), eventJSONFor("e2", "cus_1", at, `{"tokens":2}`))
	status, resp := a.call(t, http.MethodPost, "/v1/events", key.Plain, body)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, []string{"accepted", "accepted", "invalid"}, resultStatuses(t, resp))
	bad := resp["results"].([]any)[2].(map[string]any)
	assert.Equal(t, "bad", bad["event_id"])
	assert.NotEmpty(t, bad["reason"])

	status, resp = a.call(t, http.MethodPost, "/v1/events", key.Plain, body)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, []string{"duplicate", "duplicate", "invalid"}, resultStatuses(t, resp))
}

// FR-ING-01, FR-ING-09: batch-level limits.
func TestIngestBatchLimitsOverHTTP(t *testing.T) {
	a := newAPI(t)
	_, key, err := a.svc.CreateTenant(context.Background(), "Acme", "USD")
	require.NoError(t, err)

	status, resp := a.call(t, http.MethodPost, "/v1/events", key.Plain, `{"events":[]}`)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_request", errCode(resp))

	tooMany := make([]string, ingest.MaxBatchEvents+1)
	for i := range tooMany {
		tooMany[i] = `{}`
	}
	status, _ = a.call(t, http.MethodPost, "/v1/events", key.Plain, `{"events":[`+strings.Join(tooMany, ",")+`]}`)
	assert.Equal(t, http.StatusBadRequest, status)

	huge := `{"events":[{"pad":"` + strings.Repeat("x", ingest.MaxBatchBytes) + `"}]}`
	status, resp = a.call(t, http.MethodPost, "/v1/events", key.Plain, huge)
	assert.Equal(t, http.StatusRequestEntityTooLarge, status)
	assert.Equal(t, "payload_too_large", errCode(resp))

	status, _ = a.call(t, http.MethodPost, "/v1/events", key.Plain, `{"events":`)
	assert.Equal(t, http.StatusBadRequest, status)
}

func TestListEventsPaging(t *testing.T) {
	a := newAPI(t)
	_, key, err := a.svc.CreateTenant(context.Background(), "Acme", "USD")
	require.NoError(t, err)
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)

	var events []string
	for i := range 5 {
		events = append(events, eventJSONFor(fmt.Sprintf("e%d", i), "cus_1", base.Add(time.Duration(i)*time.Minute), `{}`))
	}
	events = append(events, eventJSONFor("other", "cus_2", base, `{}`))
	status, _ := a.call(t, http.MethodPost, "/v1/events", key.Plain, `{"events":[`+strings.Join(events, ",")+`]}`)
	require.Equal(t, http.StatusOK, status)

	q := url.Values{
		"customer_id": {"cus_1"},
		"from":        {base.Format(time.RFC3339)},
		"to":          {base.Add(time.Hour).Format(time.RFC3339)},
		"limit":       {"2"},
	}
	var got []string
	for page := 0; ; page++ {
		require.Less(t, page, 5, "paging must end")
		status, resp := a.call(t, http.MethodGet, "/v1/events?"+q.Encode(), key.Plain, "")
		require.Equal(t, http.StatusOK, status)
		for _, e := range resp["data"].([]any) {
			got = append(got, e.(map[string]any)["event_id"].(string))
		}
		next, ok := resp["next_cursor"].(string)
		if !ok {
			break
		}
		q.Set("cursor", next)
	}
	assert.Equal(t, []string{"e0", "e1", "e2", "e3", "e4"}, got, "in occurred_at order, one customer only")

	for name, bad := range map[string]url.Values{
		"no customer": {"from": q["from"], "to": q["to"]},
		"bad from":    {"customer_id": {"cus_1"}, "from": {"monday"}, "to": q["to"]},
		"reversed":    {"customer_id": {"cus_1"}, "from": q["to"], "to": q["from"]},
		"bad cursor":  {"customer_id": {"cus_1"}, "from": q["from"], "to": q["to"], "cursor": {"!!"}},
		"big limit":   {"customer_id": {"cus_1"}, "from": q["from"], "to": q["to"], "limit": {"1001"}},
	} {
		status, resp := a.call(t, http.MethodGet, "/v1/events?"+bad.Encode(), key.Plain, "")
		assert.Equal(t, http.StatusBadRequest, status, name)
		assert.Equal(t, "invalid_request", errCode(resp), name)
	}
}

func TestCustomersAndMetersOverHTTP(t *testing.T) {
	a := newAPI(t)
	_, key, err := a.svc.CreateTenant(context.Background(), "Acme", "USD")
	require.NoError(t, err)

	status, c := a.call(t, http.MethodPost, "/v1/customers", key.Plain, `{"external_id":"cus/1","name":"Acme"}`)
	require.Equal(t, http.StatusCreated, status)
	assert.Equal(t, "cus/1", c["external_id"])
	status, resp := a.call(t, http.MethodPost, "/v1/customers", key.Plain, `{"external_id":"cus/1"}`)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "conflict", errCode(resp))
	status, got := a.call(t, http.MethodGet, "/v1/customers/"+url.PathEscape("cus/1"), key.Plain, "")
	require.Equal(t, http.StatusOK, status, "an external ID with a slash must round-trip")
	assert.Equal(t, c["id"], got["id"])
	status, _ = a.call(t, http.MethodGet, "/v1/customers/nope", key.Plain, "")
	assert.Equal(t, http.StatusNotFound, status)

	meterBody := `{"key":"tokens","event_type":"llm.completion","aggregation":"sum","value_property":"tokens","filters":{"model":"large"}}`
	status, m := a.call(t, http.MethodPost, "/v1/meters", key.Plain, meterBody)
	require.Equal(t, http.StatusCreated, status)
	assert.Equal(t, map[string]any{"model": []any{"large"}}, m["filters"])
	status, _ = a.call(t, http.MethodPost, "/v1/meters", key.Plain, meterBody)
	assert.Equal(t, http.StatusConflict, status)
	status, resp = a.call(t, http.MethodPost, "/v1/meters", key.Plain, `{"key":"x","event_type":"e","aggregation":"sum"}`)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "value_property", resp["error"].(map[string]any)["details"].(map[string]any)["field"])

	status, list := a.call(t, http.MethodGet, "/v1/meters", key.Plain, "")
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, list["data"], 1)
	status, one := a.call(t, http.MethodGet, "/v1/meters/tokens", key.Plain, "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "sum", one["aggregation"])

	status, _ = a.call(t, http.MethodDelete, "/v1/meters/tokens", key.Plain, "")
	assert.Equal(t, http.StatusMethodNotAllowed, status, "meters cannot be deleted (FR-MTR-04)")
}

// FR-AUTH-02, FR-AUTH-04 for the Phase 1 data.
func TestPhase1TenantIsolation(t *testing.T) {
	a := newAPI(t)
	ctx := context.Background()
	_, keyA, err := a.svc.CreateTenant(ctx, "A", "USD")
	require.NoError(t, err)
	_, keyB, err := a.svc.CreateTenant(ctx, "B", "USD")
	require.NoError(t, err)
	at := time.Now().Add(-time.Hour)

	a.call(t, http.MethodPost, "/v1/customers", keyA.Plain, `{"external_id":"cus_1"}`)
	a.call(t, http.MethodPost, "/v1/meters", keyA.Plain, `{"key":"calls","event_type":"llm.completion","aggregation":"count"}`)
	a.call(t, http.MethodPost, "/v1/events", keyA.Plain, `{"events":[`+eventJSONFor("e1", "cus_1", at, `{}`)+`]}`)

	status, _ := a.call(t, http.MethodGet, "/v1/customers/cus_1", keyB.Plain, "")
	assert.Equal(t, http.StatusNotFound, status)
	status, _ = a.call(t, http.MethodGet, "/v1/meters/calls", keyB.Plain, "")
	assert.Equal(t, http.StatusNotFound, status)
	_, list := a.call(t, http.MethodGet, "/v1/meters", keyB.Plain, "")
	assert.Empty(t, list["data"])

	q := url.Values{"customer_id": {"cus_1"}, "from": {at.Add(-time.Hour).Format(time.RFC3339)}, "to": {at.Add(time.Hour).Format(time.RFC3339)}}
	_, events := a.call(t, http.MethodGet, "/v1/events?"+q.Encode(), keyB.Plain, "")
	assert.Empty(t, events["data"], "B sees none of A's events for the same customer ID")

	// B's event with the same event_id is its own, not a duplicate of A's.
	_, resp := a.call(t, http.MethodPost, "/v1/events", keyB.Plain, `{"events":[`+eventJSONFor("e1", "cus_1", at, `{"x":1}`)+`]}`)
	assert.Equal(t, []string{"accepted"}, resultStatuses(t, resp))
}
