package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/auth"
)

type apiKeyJSON struct {
	ID        uuid.UUID  `json:"id"`
	Name      string     `json:"name"`
	KeyPrefix string     `json:"key_prefix"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"`
	// Key is the plain key. It is set only in the create response.
	Key string `json:"key,omitempty"`
}

func toAPIKeyJSON(k auth.APIKey) apiKeyJSON {
	return apiKeyJSON{ID: k.ID, Name: k.Name, KeyPrefix: k.KeyPrefix, CreatedAt: k.CreatedAt, RevokedAt: k.RevokedAt}
}

// createKey handles POST /v1/api-keys (FR-AUTH-03).
func (h *handlers) createKey(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error(), nil)
		return
	}
	key, err := h.auth.CreateKey(r.Context(), p.TenantID, req.Name)
	var vErr *auth.ValidationError
	if errors.As(err, &vErr) {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, vErr.Error(), map[string]any{"field": vErr.Field})
		return
	}
	if err != nil {
		writeInternal(w, r, h.log, err)
		return
	}
	resp := toAPIKeyJSON(key.APIKey)
	resp.Key = key.Plain
	writeJSON(w, http.StatusCreated, resp)
}

// listKeys handles GET /v1/api-keys. It returns only the caller's keys
// (FR-AUTH-02).
func (h *handlers) listKeys(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	keys, err := h.auth.ListKeys(r.Context(), p.TenantID)
	if err != nil {
		writeInternal(w, r, h.log, err)
		return
	}
	data := make([]apiKeyJSON, len(keys))
	for i, k := range keys {
		data[i] = toAPIKeyJSON(k)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

// revokeKey handles POST /v1/api-keys/{id}/revoke (FR-AUTH-03). Another
// tenant's key is reported as not found, never as forbidden (FR-AUTH-02).
func (h *handlers) revokeKey(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		notFound(w, r)
		return
	}
	key, err := h.auth.RevokeKey(r.Context(), p.TenantID, id)
	if errors.Is(err, auth.ErrNotFound) {
		notFound(w, r)
		return
	}
	if err != nil {
		writeInternal(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusOK, toAPIKeyJSON(key))
}
