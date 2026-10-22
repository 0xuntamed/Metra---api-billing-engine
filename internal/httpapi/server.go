// Package httpapi is the HTTP surface of metra: routing, middleware, the
// standard error shape, and handlers.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/meter"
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

type CustomerService interface {
	Create(ctx context.Context, tenantID uuid.UUID, externalID, name string) (customer.Customer, error)
	Get(ctx context.Context, tenantID uuid.UUID, externalID string) (customer.Customer, error)
}

type MeterService interface {
	Create(ctx context.Context, tenantID uuid.UUID, d meter.Definition) (meter.Meter, error)
	List(ctx context.Context, tenantID uuid.UUID) ([]meter.Meter, error)
	Get(ctx context.Context, tenantID uuid.UUID, key string) (meter.Meter, error)
}

type EventService interface {
	Ingest(ctx context.Context, tenantID uuid.UUID, events []json.RawMessage) ([]ingest.Result, error)
	List(ctx context.Context, tenantID uuid.UUID, p ingest.ListParams) (ingest.Page, error)
}

// Pinger checks a dependency is reachable, for /readyz.
type Pinger interface {
	Ping(ctx context.Context) error
}

type Deps struct {
	Logger    *slog.Logger
	Auth      AuthService
	Customers CustomerService
	Meters    MeterService
	Events    EventService
	DB        Pinger
}

// NewHandler builds the full HTTP handler. /healthz and /readyz are public;
// everything under /v1/ needs an API key.
func NewHandler(d Deps) http.Handler {
	h := &handlers{log: d.Logger, auth: d.Auth, customers: d.Customers, meters: d.Meters, events: d.Events, db: d.DB}

	v1 := http.NewServeMux()
	v1.Handle("/v1/api-keys", methods{
		http.MethodGet:  h.listKeys,
		http.MethodPost: h.createKey,
	})
	v1.Handle("/v1/api-keys/{id}/revoke", methods{http.MethodPost: h.revokeKey})
	v1.Handle("/v1/customers", methods{http.MethodPost: h.createCustomer})
	v1.Handle("/v1/customers/{external_id}", methods{http.MethodGet: h.getCustomer})
	v1.Handle("/v1/meters", methods{
		http.MethodGet:  h.listMeters,
		http.MethodPost: h.createMeter,
	})
	v1.Handle("/v1/meters/{key}", methods{http.MethodGet: h.getMeter})
	v1.Handle("/v1/events", methods{
		http.MethodGet:  h.listEvents,
		http.MethodPost: h.ingestEvents,
	})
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
	log       *slog.Logger
	auth      AuthService
	customers CustomerService
	meters    MeterService
	events    EventService
	db        Pinger
}
