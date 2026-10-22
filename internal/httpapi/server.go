// Package httpapi is the HTTP surface of metra: routing, middleware, the
// standard error shape, and handlers.
package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/auth"
)

// Authenticator resolves an API key to its tenant.
type Authenticator interface {
	Authenticate(ctx context.Context, plain string) (auth.Principal, error)
}

// AuthService is the part of auth.Service the API needs.
type AuthService interface {
	Authenticator
	CreateKey(ctx context.Context, tenantID uuid.UUID, name string) (auth.NewKey, error)
	ListKeys(ctx context.Context, tenantID uuid.UUID) ([]auth.APIKey, error)
	RevokeKey(ctx context.Context, tenantID, keyID uuid.UUID) (auth.APIKey, error)
}

// Pinger checks a dependency is reachable, for /readyz.
type Pinger interface {
	Ping(ctx context.Context) error
}

type Deps struct {
	Logger *slog.Logger
	Auth   AuthService
	DB     Pinger
}

// NewHandler builds the full HTTP handler. /healthz and /readyz are public;
// everything under /v1/ needs an API key.
func NewHandler(d Deps) http.Handler {
	h := &handlers{log: d.Logger, auth: d.Auth, db: d.DB}

	v1 := http.NewServeMux()
	v1.Handle("/v1/api-keys", methods{
		http.MethodGet:  h.listKeys,
		http.MethodPost: h.createKey,
	})
	v1.Handle("/v1/api-keys/{id}/revoke", methods{http.MethodPost: h.revokeKey})
	v1.HandleFunc("/", notFound)

	root := http.NewServeMux()
	root.Handle("/healthz", methods{http.MethodGet: h.healthz})
	root.Handle("/readyz", methods{http.MethodGet: h.readyz})
	root.Handle("/v1/", withAuth(d.Auth, d.Logger, v1))
	root.HandleFunc("/", notFound)

	return withRequestID(withAccessLog(d.Logger, withRecover(d.Logger, root)))
}

// methods routes by HTTP method so that 405 responses use the standard error
// shape (ServeMux method patterns answer 405 in plain text).
type methods map[string]http.HandlerFunc

func (m methods) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h, ok := m[r.Method]; ok {
		h(w, r)
		return
	}
	allowed := make([]string, 0, len(m))
	for method := range m {
		allowed = append(allowed, method)
	}
	sort.Strings(allowed)
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	writeError(w, http.StatusMethodNotAllowed, codeMethodNotAllowed, "method not allowed", nil)
}

func notFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, codeNotFound, "not found", nil)
}

type handlers struct {
	log  *slog.Logger
	auth AuthService
	db   Pinger
}
