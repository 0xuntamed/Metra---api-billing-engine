package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/meter"
)

type meterJSON struct {
	ID            uuid.UUID       `json:"id"`
	Key           string          `json:"key"`
	EventType     string          `json:"event_type"`
	Aggregation   string          `json:"aggregation"`
	ValueProperty *string         `json:"value_property"`
	Filters       json.RawMessage `json:"filters"`
	CreatedAt     time.Time       `json:"created_at"`
}

func toMeterJSON(m meter.Meter) meterJSON {
	out := meterJSON{
		ID:          m.ID,
		Key:         m.Key,
		EventType:   m.EventType,
		Aggregation: string(m.Aggregation),
		Filters:     m.Filters,
		CreatedAt:   m.CreatedAt,
	}
	if m.ValueProperty != "" {
		out.ValueProperty = &m.ValueProperty
	}
	return out
}

// createMeter handles POST /v1/meters (FR-MTR-01). There is no update or
// delete: a meter never changes once created (FR-MTR-04).
func (h *handlers) createMeter(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		Key           string          `json:"key"`
		EventType     string          `json:"event_type"`
		Aggregation   string          `json:"aggregation"`
		ValueProperty string          `json:"value_property"`
		Filters       json.RawMessage `json:"filters"`
	}
	if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	m, err := h.meters.Create(r.Context(), p.TenantID, meter.Definition{
		Key:           req.Key,
		EventType:     req.EventType,
		Aggregation:   meter.Aggregation(req.Aggregation),
		ValueProperty: req.ValueProperty,
		Filters:       req.Filters,
	})
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusCreated, toMeterJSON(m))
}

// listMeters handles GET /v1/meters.
func (h *handlers) listMeters(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	ms, err := h.meters.List(r.Context(), p.TenantID)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	data := make([]meterJSON, len(ms))
	for i, m := range ms {
		data[i] = toMeterJSON(m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

// getMeter handles GET /v1/meters/{key}.
func (h *handlers) getMeter(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	m, err := h.meters.Get(r.Context(), p.TenantID, r.PathValue("key"))
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusOK, toMeterJSON(m))
}
