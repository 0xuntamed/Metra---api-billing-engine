package httpapi

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
)

type customerJSON struct {
	ID         uuid.UUID `json:"id"`
	ExternalID string    `json:"external_id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
}

func toCustomerJSON(c customer.Customer) customerJSON {
	return customerJSON{ID: c.ID, ExternalID: c.ExternalID, Name: c.Name, CreatedAt: c.CreatedAt}
}

// createCustomer handles POST /v1/customers.
func (h *handlers) createCustomer(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		ExternalID string `json:"external_id"`
		Name       string `json:"name"`
	}
	if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	c, err := h.customers.Create(r.Context(), p.TenantID, req.ExternalID, req.Name)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusCreated, toCustomerJSON(c))
}

// getCustomer handles GET /v1/customers/{external_id}. Customers are
// addressed by the tenant's own ID, the one events carry.
func (h *handlers) getCustomer(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	c, err := h.customers.Get(r.Context(), p.TenantID, r.PathValue("external_id"))
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusOK, toCustomerJSON(c))
}
