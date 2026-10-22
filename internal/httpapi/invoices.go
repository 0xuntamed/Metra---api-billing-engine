package httpapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/rating"
)

type voidJSON struct {
	VoidedAt    time.Time `json:"voided_at"`
	Reason      string    `json:"reason"`
	ContentHash string    `json:"content_hash"`
}

type lineJSON struct {
	ID            uuid.UUID        `json:"id"`
	Position      int              `json:"position"`
	Kind          string           `json:"kind"`
	Description   string           `json:"description"`
	PartStart     time.Time        `json:"part_start"`
	PartEnd       time.Time        `json:"part_end"`
	PlanVersionID uuid.UUID        `json:"plan_version_id"`
	ComponentID   *uuid.UUID       `json:"component_id"`
	MeterKey      *string          `json:"meter_key"`
	Quantity      decimal.Decimal  `json:"quantity"`
	PriorQuantity *decimal.Decimal `json:"prior_quantity"`
	AmountMinor   int64            `json:"amount_minor"`
	Lineage       *invoice.Lineage `json:"lineage"`
	// AdjustsInvoiceID names the invoice an adjustment line corrects (TL-2).
	AdjustsInvoiceID *uuid.UUID `json:"adjusts_invoice_id"`
}

type invoiceJSON struct {
	ID          uuid.UUID  `json:"id"`
	CustomerID  string     `json:"customer_id"`
	PeriodStart time.Time  `json:"period_start"`
	PeriodEnd   time.Time  `json:"period_end"`
	Status      string     `json:"status"`
	Voided      bool       `json:"voided"`
	Void        *voidJSON  `json:"void"`
	Currency    string     `json:"currency"`
	CutoffAt    time.Time  `json:"cutoff_at"`
	TotalMinor  int64      `json:"total_minor"`
	ContentHash string     `json:"content_hash"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	FinalizedAt *time.Time `json:"finalized_at"`
	Lines       []lineJSON `json:"lines"`
}

func toLineJSON(l invoice.Line) lineJSON {
	out := lineJSON{
		ID: l.ID, Position: l.Position, Kind: l.Kind, Description: l.Description,
		PartStart: l.PartStart, PartEnd: l.PartEnd, PlanVersionID: l.PlanVersionID, ComponentID: l.ComponentID,
		Quantity: l.Quantity, PriorQuantity: l.PriorQuantity, AmountMinor: l.AmountMinor, Lineage: l.Lineage,
		AdjustsInvoiceID: l.AdjustsInvoiceID,
	}
	if l.MeterKey != "" {
		out.MeterKey = &l.MeterKey
	}
	return out
}

func toInvoiceJSON(inv invoice.Invoice) invoiceJSON {
	out := invoiceJSON{
		ID: inv.ID, CustomerID: inv.CustomerExternalID, PeriodStart: inv.PeriodStart, PeriodEnd: inv.PeriodEnd,
		Status: inv.Status, Voided: inv.Void != nil, Currency: inv.Currency, CutoffAt: inv.CutoffAt,
		TotalMinor: inv.TotalMinor, ContentHash: inv.ContentHash, CreatedAt: inv.CreatedAt,
		UpdatedAt: inv.UpdatedAt, FinalizedAt: inv.FinalizedAt, Lines: make([]lineJSON, len(inv.Lines)),
	}
	if inv.Void != nil {
		out.Void = &voidJSON{VoidedAt: inv.Void.VoidedAt, Reason: inv.Void.Reason, ContentHash: inv.Void.ContentHash}
	}
	for i, l := range inv.Lines {
		out.Lines[i] = toLineJSON(l)
	}
	return out
}

// draftInvoice handles POST /v1/invoices/draft: create or refresh the
// customer's draft for a period (FR-INV-02).
func (h *handlers) draftInvoice(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		CustomerID string     `json:"customer_id"`
		Period     string     `json:"period"`
		CutoffAt   *time.Time `json:"cutoff_at"`
	}
	if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	period, err := ingest.ParseMonth(req.Period)
	if err != nil {
		writeServiceError(w, r, h.log, validate.Errorf("period", "must be a month such as 2026-09"))
		return
	}
	inv, err := h.invoices.Draft(r.Context(), p.TenantID, req.CustomerID, period, req.CutoffAt)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusOK, toInvoiceJSON(inv))
}

// getInvoice handles GET /v1/invoices/{id}.
func (h *handlers) getInvoice(w http.ResponseWriter, r *http.Request) {
	h.withInvoice(w, r, func(p auth.Principal, id uuid.UUID) {
		inv, err := h.invoices.Get(r.Context(), p.TenantID, id)
		if err != nil {
			writeServiceError(w, r, h.log, err)
			return
		}
		writeJSON(w, http.StatusOK, toInvoiceJSON(inv))
	})
}

// finalizeInvoice handles POST /v1/invoices/{id}/finalize (FR-INV-03,
// FR-INV-06). An optional expected_content_hash pins the finalize to a
// reviewed draft. The body may be empty.
func (h *handlers) finalizeInvoice(w http.ResponseWriter, r *http.Request) {
	h.withInvoice(w, r, func(p auth.Principal, id uuid.UUID) {
		var req struct {
			ExpectedContentHash string `json:"expected_content_hash"`
		}
		if r.ContentLength != 0 {
			if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
				writeBodyError(w, err)
				return
			}
		}
		inv, err := h.invoices.Finalize(r.Context(), p.TenantID, id, req.ExpectedContentHash)
		if err != nil {
			writeServiceError(w, r, h.log, err)
			return
		}
		writeJSON(w, http.StatusOK, toInvoiceJSON(inv))
	})
}

// voidInvoice handles POST /v1/invoices/{id}/void (FR-INV-05).
func (h *handlers) voidInvoice(w http.ResponseWriter, r *http.Request) {
	h.withInvoice(w, r, func(p auth.Principal, id uuid.UUID) {
		var req struct {
			Reason string `json:"reason"`
		}
		if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
			writeBodyError(w, err)
			return
		}
		inv, err := h.invoices.Void(r.Context(), p.TenantID, id, req.Reason)
		if err != nil {
			writeServiceError(w, r, h.log, err)
			return
		}
		writeJSON(w, http.StatusOK, toInvoiceJSON(inv))
	})
}

// invoiceJSONExport handles GET /v1/invoices/{id}/json: the exact canonical
// bytes, so that sha256(body) equals the content hash (FR-INV-08).
func (h *handlers) invoiceJSONExport(w http.ResponseWriter, r *http.Request) {
	h.withInvoice(w, r, func(p auth.Principal, id uuid.UUID) {
		body, err := h.invoices.Canonical(r.Context(), p.TenantID, id)
		if err != nil {
			writeServiceError(w, r, h.log, err)
			return
		}
		inv, err := h.invoices.Get(r.Context(), p.TenantID, id)
		if err != nil {
			writeServiceError(w, r, h.log, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"`+inv.ContentHash+`"`)
		_, _ = w.Write(body)
	})
}

// invoicePDF handles GET /v1/invoices/{id}/pdf (FR-INV-08).
func (h *handlers) invoicePDF(w http.ResponseWriter, r *http.Request) {
	h.withInvoice(w, r, func(p auth.Principal, id uuid.UUID) {
		pdf, err := h.invoices.PDF(r.Context(), p.TenantID, id)
		if err != nil {
			writeServiceError(w, r, h.log, err)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", `inline; filename="invoice-`+id.String()+`.pdf"`)
		_, _ = w.Write(pdf)
	})
}

type explainEventJSON struct {
	ID         uuid.UUID       `json:"id"`
	EventID    string          `json:"event_id"`
	EventType  string          `json:"event_type"`
	OccurredAt time.Time       `json:"occurred_at"`
	IngestedAt time.Time       `json:"ingested_at"`
	Properties json.RawMessage `json:"properties"`
}

type checkJSON struct {
	Aggregation string          `json:"aggregation"`
	Quantity    decimal.Decimal `json:"quantity"`
	Recomputed  decimal.Decimal `json:"recomputed"`
	Matches     bool            `json:"matches"`
}

// explainLine handles GET /v1/invoices/{id}/lines/{line_id}/explain
// (FR-EXP-01..03): the calculation steps and a page of the events behind
// the line. The first page also re-checks the line against its events.
func (h *handlers) explainLine(w http.ResponseWriter, r *http.Request) {
	h.withInvoice(w, r, func(p auth.Principal, id uuid.UUID) {
		lineID, err := uuid.Parse(r.PathValue("line_id"))
		if err != nil {
			notFound(w, r)
			return
		}
		limit := 100
		if s := r.URL.Query().Get("limit"); s != "" {
			if limit, err = strconv.Atoi(s); err != nil {
				writeServiceError(w, r, h.log, validate.Errorf("limit", "must be a number"))
				return
			}
		}
		ex, err := h.invoices.Explain(r.Context(), p.TenantID, id, lineID, r.URL.Query().Get("cursor"), limit)
		if err != nil {
			writeServiceError(w, r, h.log, err)
			return
		}
		out := struct {
			Line       lineJSON           `json:"line"`
			Steps      []rating.Step      `json:"steps"`
			Check      *checkJSON         `json:"check"`
			Events     []explainEventJSON `json:"events"`
			NextCursor *string            `json:"next_cursor"`
		}{Line: toLineJSON(ex.Line), Steps: ex.Line.Steps, Events: make([]explainEventJSON, len(ex.Events))}
		if ex.Check != nil {
			out.Check = &checkJSON{Aggregation: ex.Check.Aggregation, Quantity: ex.Check.Quantity, Recomputed: ex.Check.Recomputed, Matches: true}
		}
		for i, e := range ex.Events {
			out.Events[i] = explainEventJSON{ID: e.ID, EventID: e.EventID, EventType: e.EventType,
				OccurredAt: e.OccurredAt, IngestedAt: e.IngestedAt, Properties: e.Properties}
		}
		if ex.NextCursor != "" {
			out.NextCursor = &ex.NextCursor
		}
		writeJSON(w, http.StatusOK, out)
	})
}

// listCustomerInvoices handles GET /v1/customers/{external_id}/invoices.
func (h *handlers) listCustomerInvoices(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	list, err := h.invoices.List(r.Context(), p.TenantID, r.PathValue("external_id"))
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	type summaryJSON struct {
		ID          uuid.UUID  `json:"id"`
		PeriodStart time.Time  `json:"period_start"`
		PeriodEnd   time.Time  `json:"period_end"`
		Status      string     `json:"status"`
		Voided      bool       `json:"voided"`
		Currency    string     `json:"currency"`
		TotalMinor  int64      `json:"total_minor"`
		ContentHash string     `json:"content_hash"`
		CreatedAt   time.Time  `json:"created_at"`
		FinalizedAt *time.Time `json:"finalized_at"`
	}
	data := make([]summaryJSON, len(list))
	for i, s := range list {
		data[i] = summaryJSON(s)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

func (h *handlers) withInvoice(w http.ResponseWriter, r *http.Request, fn func(auth.Principal, uuid.UUID)) {
	p, _ := auth.PrincipalFrom(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		notFound(w, r)
		return
	}
	fn(p, id)
}
