package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/ingest"
)

type ingestResultJSON struct {
	EventID string        `json:"event_id"`
	Status  ingest.Status `json:"status"`
	Reason  string        `json:"reason,omitempty"`
}

// ingestEvents handles POST /v1/events (FR-ING-01..09). A well-formed batch
// always gets 200 with one result per event, in input order; one bad event
// never fails the batch (FR-ING-05).
func (h *handlers) ingestEvents(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		Events []json.RawMessage `json:"events"`
	}
	if err := decodeJSON(w, r, &req, ingest.MaxBatchBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	results, err := h.events.Ingest(r.Context(), p.TenantID, req.Events)
	if errors.Is(err, ingest.ErrBatchSize) {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "events must hold 1 to 1000 events", nil)
		return
	}
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	out := make([]ingestResultJSON, len(results))
	for i, res := range results {
		out[i] = ingestResultJSON{EventID: res.EventID, Status: res.Status, Reason: res.Reason}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out})
}

type eventJSON struct {
	ID         uuid.UUID       `json:"id"`
	EventID    string          `json:"event_id"`
	CustomerID string          `json:"customer_id"`
	EventType  string          `json:"event_type"`
	OccurredAt time.Time       `json:"occurred_at"`
	IngestedAt time.Time       `json:"ingested_at"`
	Properties json.RawMessage `json:"properties"`
}

// listEvents handles GET /v1/events?customer_id=&from=&to=&limit=&cursor=.
func (h *handlers) listEvents(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	q := r.URL.Query()
	params := ingest.ListParams{CustomerExternalID: q.Get("customer_id"), Cursor: q.Get("cursor")}

	for name, dst := range map[string]*time.Time{"from": &params.From, "to": &params.To} {
		t, err := time.Parse(time.RFC3339Nano, q.Get(name))
		if err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidRequest, name+" must be an RFC 3339 timestamp",
				map[string]any{"field": name})
			return
		}
		*dst = t
	}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidRequest, "limit must be a number", map[string]any{"field": "limit"})
			return
		}
		params.Limit = n
	}

	page, err := h.events.List(r.Context(), p.TenantID, params)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	data := make([]eventJSON, len(page.Events))
	for i, e := range page.Events {
		data[i] = eventJSON{
			ID:         e.ID,
			EventID:    e.EventID,
			CustomerID: e.CustomerExternalID,
			EventType:  e.EventType,
			OccurredAt: e.OccurredAt,
			IngestedAt: e.IngestedAt,
			Properties: e.Properties,
		}
	}
	var next *string
	if page.NextCursor != "" {
		next = &page.NextCursor
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "next_cursor": next})
}
