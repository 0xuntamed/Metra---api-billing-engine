package httpapi

import (
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/outbox"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

// entitlement handles GET /v1/customers/{external_id}/entitlements/{meter}
// (FR-LIM-01): this month's usage, the limits, and what remains.
func (h *handlers) entitlement(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	ent, err := h.limits.Entitlement(r.Context(), p.TenantID, r.PathValue("external_id"), r.PathValue("meter"))
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Meter       string           `json:"meter"`
		Aggregation string           `json:"aggregation"`
		PeriodStart time.Time        `json:"period_start"`
		PeriodEnd   time.Time        `json:"period_end"`
		Used        decimal.Decimal  `json:"used"`
		SoftLimit   *decimal.Decimal `json:"soft_limit"`
		HardLimit   *decimal.Decimal `json:"hard_limit"`
		Remaining   *decimal.Decimal `json:"remaining"`
		SoftReached bool             `json:"soft_reached"`
		HardReached bool             `json:"hard_reached"`
		AsOf        time.Time        `json:"as_of"`
	}{
		Meter: ent.MeterKey, Aggregation: string(ent.Aggregation), PeriodStart: ent.PeriodStart, PeriodEnd: ent.PeriodEnd,
		Used: ent.Used, SoftLimit: ent.SoftLimit, HardLimit: ent.HardLimit, Remaining: ent.Remaining,
		SoftReached: ent.SoftReached, HardReached: ent.HardReached, AsOf: ent.AsOf,
	})
}

// usageSeries handles GET /v1/customers/{external_id}/usage?meter=&from=&to=&granularity=
// (section 11): usage over time from rollups.
func (h *handlers) usageSeries(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	q := r.URL.Query()
	var bounds [2]time.Time
	for i, name := range []string{"from", "to"} {
		t, err := time.Parse(time.RFC3339Nano, q.Get(name))
		if err != nil {
			writeServiceError(w, r, h.log, validate.Errorf(name, "must be an RFC 3339 timestamp"))
			return
		}
		bounds[i] = t
	}
	granularity := q.Get("granularity")
	if granularity == "" {
		granularity = "hour"
	}
	points, err := h.limits.Usage(r.Context(), p.TenantID, r.PathValue("external_id"), q.Get("meter"), bounds[0], bounds[1], granularity)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	type pointJSON struct {
		Start  time.Time       `json:"start"`
		Value  decimal.Decimal `json:"value"`
		Events int64           `json:"events"`
	}
	data := make([]pointJSON, len(points))
	for i, pt := range points {
		data[i] = pointJSON(pt)
	}
	writeJSON(w, http.StatusOK, map[string]any{"meter": q.Get("meter"), "granularity": granularity, "data": data})
}

type endpointJSON struct {
	ID         uuid.UUID  `json:"id"`
	URL        string     `json:"url"`
	Events     []string   `json:"events"`
	CreatedAt  time.Time  `json:"created_at"`
	DisabledAt *time.Time `json:"disabled_at"`
	// Secret signs every request; it is returned only at creation.
	Secret string `json:"secret,omitempty"`
}

func toEndpointJSON(e outbox.Endpoint) endpointJSON {
	return endpointJSON{ID: e.ID, URL: e.URL, Events: e.Events, CreatedAt: e.CreatedAt, DisabledAt: e.DisabledAt, Secret: e.Secret}
}

// createWebhookEndpoint handles POST /v1/webhooks/endpoints (FR-WHK-01).
func (h *handlers) createWebhookEndpoint(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		URL    string   `json:"url"`
		Events []string `json:"events"`
	}
	if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	ep, err := h.webhooks.Create(r.Context(), p.TenantID, req.URL, req.Events)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusCreated, toEndpointJSON(ep))
}

// listWebhookEndpoints handles GET /v1/webhooks/endpoints.
func (h *handlers) listWebhookEndpoints(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	eps, err := h.webhooks.List(r.Context(), p.TenantID)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	data := make([]endpointJSON, len(eps))
	for i, ep := range eps {
		data[i] = toEndpointJSON(ep)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

// disableWebhookEndpoint handles POST /v1/webhooks/endpoints/{id}/disable.
func (h *handlers) disableWebhookEndpoint(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		notFound(w, r)
		return
	}
	ep, err := h.webhooks.Disable(r.Context(), p.TenantID, id)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusOK, toEndpointJSON(ep))
}
