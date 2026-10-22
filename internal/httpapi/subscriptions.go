package httpapi

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

type subscriptionJSON struct {
	ID         uuid.UUID  `json:"id"`
	CustomerID string     `json:"customer_id"`
	Plan       string     `json:"plan"`
	Version    int        `json:"version"`
	StartsAt   time.Time  `json:"starts_at"`
	EndsAt     *time.Time `json:"ends_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

func toSubscriptionJSON(s plan.Subscription) subscriptionJSON {
	return subscriptionJSON{
		ID: s.ID, CustomerID: s.CustomerExternalID, Plan: s.PlanKey, Version: s.Version,
		StartsAt: s.StartsAt, EndsAt: s.EndsAt, CreatedAt: s.CreatedAt,
	}
}

func requireTime(field string, t time.Time) error {
	if t.IsZero() {
		return validate.Errorf(field, "is required")
	}
	return nil
}

// subscribe handles POST /v1/subscriptions (FR-PLN-06).
func (h *handlers) subscribe(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		CustomerID string     `json:"customer_id"`
		Plan       string     `json:"plan"`
		Version    int        `json:"version"`
		StartsAt   time.Time  `json:"starts_at"`
		EndsAt     *time.Time `json:"ends_at"`
	}
	if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	if err := requireTime("starts_at", req.StartsAt); err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	s, err := h.plans.Subscribe(r.Context(), p.TenantID, plan.SubscribeInput{
		CustomerExternalID: req.CustomerID, PlanKey: req.Plan, Version: req.Version,
		StartsAt: req.StartsAt, EndsAt: req.EndsAt,
	})
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusCreated, toSubscriptionJSON(s))
}

// endSubscription handles POST /v1/subscriptions/{id}/end.
func (h *handlers) endSubscription(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		notFound(w, r)
		return
	}
	var req struct {
		EndsAt time.Time `json:"ends_at"`
	}
	if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	if err := requireTime("ends_at", req.EndsAt); err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	s, err := h.plans.EndSubscription(r.Context(), p.TenantID, id, req.EndsAt)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusOK, toSubscriptionJSON(s))
}

// changeSubscription handles POST /v1/subscriptions/{id}/change: end the
// subscription at `at` and start the new plan version there, atomically
// (FR-PLN-07). It returns the new subscription.
func (h *handlers) changeSubscription(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		notFound(w, r)
		return
	}
	var req struct {
		Plan    string    `json:"plan"`
		Version int       `json:"version"`
		At      time.Time `json:"at"`
	}
	if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	if err := requireTime("at", req.At); err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	s, err := h.plans.ChangeSubscription(r.Context(), p.TenantID, id, plan.ChangeInput{PlanKey: req.Plan, Version: req.Version, At: req.At})
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusOK, toSubscriptionJSON(s))
}

// listCustomerSubscriptions handles GET /v1/customers/{external_id}/subscriptions.
func (h *handlers) listCustomerSubscriptions(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	subs, err := h.plans.ListSubscriptions(r.Context(), p.TenantID, r.PathValue("external_id"))
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	data := make([]subscriptionJSON, len(subs))
	for i, s := range subs {
		data[i] = toSubscriptionJSON(s)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}
