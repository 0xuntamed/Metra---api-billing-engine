package httpapi

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

// The health view's reads (FR-UI-06, ADR-0012).

type bucketJSON struct {
	Start     time.Time `json:"start"`
	Accepted  int64     `json:"accepted"`
	Duplicate int64     `json:"duplicate"`
	Conflict  int64     `json:"conflict"`
	Invalid   int64     `json:"invalid"`
	Late      int64     `json:"late"`
}

// ingestStats handles GET /v1/stats/ingest?from=&to=&granularity=: ingest
// outcomes per minute, hour, or day. Buckets with nothing in them are
// left out.
func (h *handlers) ingestStats(w http.ResponseWriter, r *http.Request) {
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
	buckets, err := h.health.Ingest(r.Context(), p.TenantID, bounds[0], bounds[1], granularity)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	var total bucketJSON
	data := make([]bucketJSON, len(buckets))
	for i, b := range buckets {
		data[i] = bucketJSON(b)
		total.Accepted += b.Accepted
		total.Duplicate += b.Duplicate
		total.Conflict += b.Conflict
		total.Invalid += b.Invalid
		total.Late += b.Late
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"granularity": granularity, "from": bounds[0], "to": bounds[1], "data": data,
		"totals": map[string]int64{
			"accepted": total.Accepted, "duplicate": total.Duplicate, "conflict": total.Conflict,
			"invalid": total.Invalid, "late": total.Late,
		},
	})
}

// pipelineStats handles GET /v1/stats/pipeline: rollup lag per meter and
// the reconciliation checks made at finalize.
func (h *handlers) pipelineStats(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	pl, err := h.health.Pipeline(r.Context(), p.TenantID)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	type meterJSON struct {
		Meter           string     `json:"meter"`
		RolledUpThrough *time.Time `json:"rolled_up_through"`
		PendingEvents   int64      `json:"pending_events"`
		LagSeconds      int64      `json:"lag_seconds"`
	}
	type checkJSON struct {
		InvoiceID  uuid.UUID `json:"invoice_id"`
		CustomerID string    `json:"customer_id"`
		Period     string    `json:"period"`
		CutoffAt   time.Time `json:"cutoff_at"`
		Outcome    string    `json:"outcome"`
		Detail     *string   `json:"detail"`
		CheckedAt  time.Time `json:"checked_at"`
	}
	meters := make([]meterJSON, len(pl.Meters))
	for i, m := range pl.Meters {
		meters[i] = meterJSON(m)
	}
	checks := make([]checkJSON, len(pl.RecentChecks))
	for i, c := range pl.RecentChecks {
		checks[i] = checkJSON{
			InvoiceID: c.InvoiceID, CustomerID: c.CustomerID, Period: c.Period.String(), CutoffAt: c.CutoffAt,
			Outcome: c.Outcome, Detail: nullable(c.Detail), CheckedAt: c.CheckedAt,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"as_of":  pl.AsOf,
		"meters": meters,
		"reconciliation": map[string]any{
			"ok_last_30_days": pl.ChecksOK, "mismatch_last_30_days": pl.ChecksMismatch, "recent": checks,
		},
	})
}
