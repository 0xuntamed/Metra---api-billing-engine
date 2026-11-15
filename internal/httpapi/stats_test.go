package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The health view's endpoints (FR-UI-06, ADR-0012).

func statsPath(from, to time.Time, granularity string) string {
	q := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
	if granularity != "" {
		q.Set("granularity", granularity)
	}
	return "/v1/stats/ingest?" + q.Encode()
}

func TestIngestStatsOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupPlanTenant(t, a)
	now := time.Now().UTC()
	lastMonth := time.Date(now.Year(), now.Month(), 1, 12, 0, 0, 0, time.UTC).AddDate(0, 0, -2)
	body := fmt.Sprintf(`{"events":[%s,%s,{"event_id":"bad"}]}`,
		eventJSONFor("e1", "cus_1", now.Add(-time.Minute), `{"tokens":1}`), eventJSONFor("e2", "cus_1", lastMonth, `{"tokens":2}`))
	status, resp := a.call(t, http.MethodPost, "/v1/events", key, body)
	require.Equal(t, http.StatusOK, status, resp)
	status, resp = a.call(t, http.MethodPost, "/v1/events", key, body)
	require.Equal(t, http.StatusOK, status, resp)
	require.NoError(t, a.stats.Flush(context.Background()))

	status, resp = a.call(t, http.MethodGet, statsPath(now.Add(-time.Hour), now.Add(time.Hour), ""), key, "")
	require.Equal(t, http.StatusOK, status, resp)
	assert.Equal(t, "hour", resp["granularity"], "the default")
	assert.Equal(t, map[string]any{
		"accepted": 2.0, "duplicate": 2.0, "conflict": 0.0, "invalid": 2.0, "late": 1.0,
	}, resp["totals"])
	data := resp["data"].([]any)
	require.NotEmpty(t, data)
	bucket := data[0].(map[string]any)
	assert.Contains(t, bucket, "start")
	assert.Contains(t, bucket, "late")

	// FR-AUTH-04: another tenant sees none of it.
	other := setupPlanTenant(t, a)
	status, resp = a.call(t, http.MethodGet, statsPath(now.Add(-time.Hour), now.Add(time.Hour), "minute"), other, "")
	require.Equal(t, http.StatusOK, status, resp)
	assert.Empty(t, resp["data"])
	assert.Equal(t, 0.0, resp["totals"].(map[string]any)["accepted"])
}

func TestIngestStatsErrorsOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupPlanTenant(t, a)
	now := time.Now().UTC()
	for name, path := range map[string]string{
		"no from":             "/v1/stats/ingest?to=" + url.QueryEscape(now.Format(time.RFC3339)),
		"bad to":              "/v1/stats/ingest?from=" + url.QueryEscape(now.Format(time.RFC3339)) + "&to=yesterday",
		"unknown granularity": statsPath(now.Add(-time.Hour), now, "week"),
		"backwards":           statsPath(now, now.Add(-time.Hour), "hour"),
		"too long":            statsPath(now.Add(-72*time.Hour), now, "minute"),
	} {
		status, resp := a.call(t, http.MethodGet, path, key, "")
		assert.Equal(t, http.StatusBadRequest, status, name)
		assert.Equal(t, "invalid_request", resp["error"].(map[string]any)["code"], name)
	}
	status, _ := a.call(t, http.MethodGet, statsPath(now.Add(-time.Hour), now, "hour"), "", "")
	assert.Equal(t, http.StatusUnauthorized, status)
}

func TestPipelineStatsOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupPlanTenant(t, a)
	a.sendTokens(t, key, time.Now().Add(-time.Minute), "1", "2")

	status, resp := a.call(t, http.MethodGet, "/v1/stats/pipeline", key, "")
	require.Equal(t, http.StatusOK, status, resp)
	assert.NotEmpty(t, resp["as_of"])
	meters := resp["meters"].([]any)
	require.Len(t, meters, 1)
	m := meters[0].(map[string]any)
	assert.Equal(t, "tokens", m["meter"])
	assert.Nil(t, m["rolled_up_through"])
	assert.Equal(t, 2.0, m["pending_events"])
	assert.Equal(t, map[string]any{"ok_last_30_days": 0.0, "mismatch_last_30_days": 0.0, "recent": []any{}}, resp["reconciliation"])

	a.rollUp(t)
	status, resp = a.call(t, http.MethodGet, "/v1/stats/pipeline", key, "")
	require.Equal(t, http.StatusOK, status, resp)
	m = resp["meters"].([]any)[0].(map[string]any)
	assert.NotNil(t, m["rolled_up_through"])
	assert.Equal(t, 0.0, m["pending_events"])
	assert.Equal(t, 0.0, m["lag_seconds"])

	other := setupPlanTenant(t, a)
	status, resp = a.call(t, http.MethodGet, "/v1/stats/pipeline", other, "")
	require.Equal(t, http.StatusOK, status, resp)
	m = resp["meters"].([]any)[0].(map[string]any)
	assert.Equal(t, 0.0, m["pending_events"], "FR-AUTH-04")
}
