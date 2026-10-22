package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Phase 3 endpoints over HTTP against a real Postgres.

// setupBilling creates, over the API, a tenant billing cus_1 on the worked
// example plan from Sept 1, 2026, with 9M tokens of September usage.
func setupBilling(t *testing.T, a *api) string {
	t.Helper()
	key := setupPlanTenant(t, a) // tokens meter, cus_1
	steps := []struct{ path, body string }{
		{"/v1/plans", `{"key":"pro","name":"Pro"}`},
		{"/v1/plans/pro/versions", workedExampleVersion},
		{"/v1/plans/pro/versions/1/publish", ""},
		{"/v1/subscriptions", `{"customer_id":"cus_1","plan":"pro","version":1,"starts_at":"2026-09-01T00:00:00Z"}`},
	}
	for _, s := range steps {
		status, resp := a.call(t, http.MethodPost, s.path, key, s.body)
		require.Less(t, status, 300, "%s: %v", s.path, resp)
	}
	var events []string
	for i, n := range []string{"4000000", "3000000", "2000000"} {
		events = append(events, eventJSONFor("e"+n, "cus_1", time.Date(2026, 9, 3+i*10, 0, 0, 0, 0, time.UTC), `{"tokens":`+n+`}`))
	}
	status, _ := a.call(t, http.MethodPost, "/v1/events", key, `{"events":[`+strings.Join(events, ",")+`]}`)
	require.Equal(t, http.StatusOK, status)
	return key
}

func (a *api) raw(t *testing.T, method, path, key string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, a.srv.URL+path, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := a.srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, body
}

func TestInvoiceLifecycleOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupBilling(t, a)

	status, draft := a.call(t, http.MethodPost, "/v1/invoices/draft", key, `{"customer_id":"cus_1","period":"2026-09"}`)
	require.Equal(t, http.StatusOK, status, draft)
	assert.Equal(t, "draft", draft["status"])
	// 49.00 fee + 14,500.00 tokens; usage is far above the 100.00 commit.
	assert.Equal(t, float64(1_454_900), draft["total_minor"])
	id := draft["id"].(string)

	var tokensLine map[string]any
	for _, l := range draft["lines"].([]any) {
		if line := l.(map[string]any); line["meter_key"] == "tokens" {
			tokensLine = line
		}
	}
	require.NotNil(t, tokensLine)
	assert.Equal(t, "9000000", tokensLine["quantity"])

	status, ex := a.call(t, http.MethodGet, "/v1/invoices/"+id+"/lines/"+tokensLine["id"].(string)+"/explain?limit=2", key, "")
	require.Equal(t, http.StatusOK, status, ex)
	check := ex["check"].(map[string]any)
	assert.Equal(t, true, check["matches"])
	assert.Equal(t, "9000000", check["recomputed"])
	assert.Len(t, ex["events"], 2)
	assert.NotNil(t, ex["next_cursor"])
	assert.NotEmpty(t, ex["steps"])

	a.rollUp(t)
	status, fin := a.call(t, http.MethodPost, "/v1/invoices/"+id+"/finalize", key, "")
	require.Equal(t, http.StatusOK, status, fin)
	assert.Equal(t, "finalized", fin["status"])
	status, again := a.call(t, http.MethodPost, "/v1/invoices/"+id+"/finalize", key, `{}`)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, fin["content_hash"], again["content_hash"], "finalize is idempotent")

	code, header, body := a.raw(t, http.MethodGet, "/v1/invoices/"+id+"/json", key)
	require.Equal(t, http.StatusOK, code)
	sum := sha256.Sum256(body)
	assert.Equal(t, fin["content_hash"], hex.EncodeToString(sum[:]), "sha256 of the export is the content hash")
	assert.Equal(t, `"`+fin["content_hash"].(string)+`"`, header.Get("ETag"))

	code, header, body = a.raw(t, http.MethodGet, "/v1/invoices/"+id+"/pdf", key)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "application/pdf", header.Get("Content-Type"))
	assert.True(t, strings.HasPrefix(string(body), "%PDF-"))

	status, resp2 := a.call(t, http.MethodPost, "/v1/invoices/draft", key, `{"customer_id":"cus_1","period":"2026-09"}`)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "period_finalized", errCode(resp2))

	status, voided := a.call(t, http.MethodPost, "/v1/invoices/"+id+"/void", key, `{"reason":"duplicate"}`)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, true, voided["voided"])
	assert.Equal(t, fin["content_hash"], voided["content_hash"])

	status, replacement := a.call(t, http.MethodPost, "/v1/invoices/draft", key, `{"customer_id":"cus_1","period":"2026-09"}`)
	require.Equal(t, http.StatusOK, status)
	assert.NotEqual(t, id, replacement["id"])

	status, list := a.call(t, http.MethodGet, "/v1/customers/cus_1/invoices", key, "")
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, list["data"], 2)
}

func TestInvoiceErrorsOverHTTP(t *testing.T) {
	a := newAPI(t)
	key := setupBilling(t, a)

	status, resp := a.call(t, http.MethodPost, "/v1/invoices/draft", key, `{"customer_id":"nobody","period":"2026-09"}`)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Contains(t, resp["error"].(map[string]any)["message"], "nobody")

	status, _ = a.call(t, http.MethodPost, "/v1/invoices/draft", key, `{"customer_id":"cus_1","period":"September"}`)
	assert.Equal(t, http.StatusBadRequest, status)

	// The current month's watermark is in the future.
	thisMonth := time.Now().UTC().Format("2006-01")
	status, draft := a.call(t, http.MethodPost, "/v1/invoices/draft", key, `{"customer_id":"cus_1","period":"`+thisMonth+`"}`)
	require.Equal(t, http.StatusOK, status)
	status, resp = a.call(t, http.MethodPost, "/v1/invoices/"+draft["id"].(string)+"/finalize", key, "")
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "not_eligible", errCode(resp))

	status, resp = a.call(t, http.MethodPost, "/v1/invoices/"+draft["id"].(string)+"/void", key, `{"reason":"x"}`)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "not_finalized", errCode(resp))

	// FR-AUTH-02: another tenant sees nothing.
	_, other, err := a.svc.CreateTenant(context.Background(), "Other", "USD")
	require.NoError(t, err)
	id := draft["id"].(string)
	for _, path := range []string{"/v1/invoices/" + id, "/v1/invoices/" + id + "/json", "/v1/invoices/" + id + "/pdf"} {
		status, _ := a.call(t, http.MethodGet, path, other.Plain, "")
		assert.Equal(t, http.StatusNotFound, status, path)
	}
	status, _ = a.call(t, http.MethodPost, "/v1/invoices/"+id+"/finalize", other.Plain, "")
	assert.Equal(t, http.StatusNotFound, status)
	line := draft["lines"].([]any)[0].(map[string]any)["id"].(string)
	status, _ = a.call(t, http.MethodGet, "/v1/invoices/"+id+"/lines/"+line+"/explain", other.Plain, "")
	assert.Equal(t, http.StatusNotFound, status)
}
