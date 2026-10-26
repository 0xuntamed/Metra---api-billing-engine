package httpapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/rating"
	"github.com/untamedbilal/metra/internal/simulate"
)

// Phase 5 endpoints: the simulator (FR-SIM-*), and the lists and the price
// preview the dashboard needs (FR-UI-*).

type simulationJSON struct {
	ID                 uuid.UUID `json:"id"`
	Period             string    `json:"period"`
	Plan               string    `json:"plan"`
	Version            int       `json:"version"`
	CandidateVersionID uuid.UUID `json:"candidate_version_id"`
	Currency           string    `json:"currency"`
	// CustomerIDs is null for all customers subscribed in the period.
	CustomerIDs []string   `json:"customer_ids"`
	Status      string     `json:"status"`
	Attempts    int        `json:"attempts"`
	CutoffAt    *time.Time `json:"cutoff_at"`
	ErrorCode   *string    `json:"error_code"`
	// The rest are null until the simulation succeeds.
	Customers           *int       `json:"customers"`
	Skipped             *int       `json:"skipped"`
	CurrentTotalMinor   *int64     `json:"current_total_minor"`
	SimulatedTotalMinor *int64     `json:"simulated_total_minor"`
	ChangeMinor         *int64     `json:"change_minor"`
	CreatedAt           time.Time  `json:"created_at"`
	StartedAt           *time.Time `json:"started_at"`
	FinishedAt          *time.Time `json:"finished_at"`
}

func toSimulationJSON(s simulate.Simulation) simulationJSON {
	out := simulationJSON{
		ID: s.ID, Period: s.Period.String(), Plan: s.PlanKey, Version: s.Version, CandidateVersionID: s.CandidateVersionID,
		Currency: s.Currency, CustomerIDs: s.CustomerIDs, Status: s.Status, Attempts: s.Attempts, CutoffAt: s.CutoffAt,
		CreatedAt: s.CreatedAt, StartedAt: s.StartedAt, FinishedAt: s.FinishedAt,
	}
	if s.ErrorCode != "" {
		out.ErrorCode = &s.ErrorCode
	}
	if s.Status == simulate.StatusSucceeded {
		out.Customers, out.Skipped = &s.Customers, &s.Skipped
		out.CurrentTotalMinor, out.SimulatedTotalMinor, out.ChangeMinor = &s.CurrentTotalMinor, &s.SimulatedTotalMinor, &s.ChangeMinor
	}
	return out
}

type simulationResultJSON struct {
	CustomerID          string     `json:"customer_id"`
	Basis               string     `json:"basis"`
	InvoiceID           *uuid.UUID `json:"invoice_id"`
	CutoffAt            time.Time  `json:"cutoff_at"`
	CurrentTotalMinor   int64      `json:"current_total_minor"`
	SimulatedTotalMinor int64      `json:"simulated_total_minor"`
	DiffMinor           int64      `json:"diff_minor"`
}

// createSimulation handles POST /v1/simulations (FR-SIM-01). The worker
// runs it; poll GET /v1/simulations/{id} for the result.
func (h *handlers) createSimulation(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		Period      string   `json:"period"`
		Plan        string   `json:"plan"`
		Version     int      `json:"version"`
		CustomerIDs []string `json:"customer_ids"`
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
	sim, err := h.simulations.Create(r.Context(), p.TenantID, simulate.Request{
		Period: period, PlanKey: req.Plan, Version: req.Version, CustomerIDs: req.CustomerIDs,
	})
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusAccepted, toSimulationJSON(sim))
}

// listSimulations handles GET /v1/simulations?cursor=&limit=, newest first.
func (h *handlers) listSimulations(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	limit, ok := h.pageLimit(w, r, 50)
	if !ok {
		return
	}
	sims, next, err := h.simulations.List(r.Context(), p.TenantID, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	data := make([]simulationJSON, len(sims))
	for i, s := range sims {
		data[i] = toSimulationJSON(s)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "next_cursor": nullable(next)})
}

// getSimulation handles GET /v1/simulations/{id}?cursor=&limit=: the
// simulation with a page of its results, by customer ID (FR-SIM-03).
func (h *handlers) getSimulation(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		notFound(w, r)
		return
	}
	limit, ok := h.pageLimit(w, r, 100)
	if !ok {
		return
	}
	sim, err := h.simulations.Get(r.Context(), p.TenantID, id)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	results, next, err := h.simulations.Results(r.Context(), p.TenantID, id, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	data := make([]simulationResultJSON, len(results))
	for i, res := range results {
		data[i] = simulationResultJSON(res)
	}
	writeJSON(w, http.StatusOK, struct {
		simulationJSON
		Results    []simulationResultJSON `json:"results"`
		NextCursor *string                `json:"next_cursor"`
	}{toSimulationJSON(sim), data, nullable(next)})
}

// listCustomers handles GET /v1/customers?cursor=&limit=, by external ID.
func (h *handlers) listCustomers(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	limit, ok := h.pageLimit(w, r, 100)
	if !ok {
		return
	}
	cs, next, err := h.customers.List(r.Context(), p.TenantID, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	data := make([]customerJSON, len(cs))
	for i, c := range cs {
		data[i] = toCustomerJSON(c)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "next_cursor": nullable(next)})
}

// listPlans handles GET /v1/plans: every plan with all its versions.
func (h *handlers) listPlans(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	plans, err := h.plans.ListPlans(r.Context(), p.TenantID)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	data := make([]planJSON, len(plans))
	for i, pl := range plans {
		data[i] = planJSON{ID: pl.ID, Key: pl.Key, Name: pl.Name, CreatedAt: pl.CreatedAt, Versions: make([]versionJSON, len(pl.Versions))}
		for j, v := range pl.Versions {
			data[i].Versions[j] = toVersionJSON(v)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

type previewLineJSON struct {
	// ComponentID is the component's position in the request, from 1;
	// null for a minimum-commit top-up.
	ComponentID *string         `json:"component_id"`
	Kind        string          `json:"kind"`
	Description string          `json:"description"`
	MeterKey    *string         `json:"meter_key"`
	Quantity    decimal.Decimal `json:"quantity"`
	AmountMinor int64           `json:"amount_minor"`
	Steps       []rating.Step   `json:"steps"`
}

// pricePreview handles POST /v1/price-preview: a plan version, which need
// not exist, priced for a whole month at the given usage per meter
// (FR-UI-02). The dashboard's live preview calls it, so prices are only
// ever computed by the rating library (FR-SIM-04). Nothing is stored.
func (h *handlers) pricePreview(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		MinimumCommit *decimal.Decimal           `json:"minimum_commit"`
		Components    []componentJSON            `json:"components"`
		Usage         map[string]decimal.Decimal `json:"usage"`
	}
	if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	in := plan.VersionInput{MinimumCommit: req.MinimumCommit, Components: make([]rating.Component, len(req.Components))}
	for i, c := range req.Components {
		in.Components[i] = c.toRating()
	}
	pv, err := h.invoices.Preview(r.Context(), p.TenantID, in, req.Usage)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	lines := make([]previewLineJSON, len(pv.Lines))
	for i, l := range pv.Lines {
		lj := previewLineJSON{
			ComponentID: nullable(l.ComponentID), Kind: string(l.Kind), Description: l.Description,
			MeterKey: nullable(l.MeterKey), Quantity: l.Quantity, AmountMinor: l.AmountMinor, Steps: l.Steps,
		}
		if lj.Steps == nil {
			lj.Steps = []rating.Step{}
		}
		lines[i] = lj
	}
	writeJSON(w, http.StatusOK, map[string]any{"currency": pv.Currency, "total_minor": pv.TotalMinor, "lines": lines})
}

// pageLimit reads ?limit=, 1 to 1000, with a default. It answers the
// request itself when the value is bad.
func (h *handlers) pageLimit(w http.ResponseWriter, r *http.Request, def int) (int, bool) {
	s := r.URL.Query().Get("limit")
	if s == "" {
		return def, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 1000 {
		writeServiceError(w, r, h.log, validate.Errorf("limit", "must be a number from 1 to 1000"))
		return 0, false
	}
	return n, true
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
