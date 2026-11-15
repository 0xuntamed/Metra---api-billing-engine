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
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/health"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/limit"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/outbox"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/simulate"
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
	List(ctx context.Context, tenantID uuid.UUID, cursor string, limit int) ([]customer.Customer, string, error)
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

type PlanService interface {
	CreatePlan(ctx context.Context, tenantID uuid.UUID, key, name string) (plan.Plan, error)
	GetPlan(ctx context.Context, tenantID uuid.UUID, key string) (plan.Plan, error)
	ListPlans(ctx context.Context, tenantID uuid.UUID) ([]plan.Plan, error)
	CreateVersion(ctx context.Context, tenantID uuid.UUID, planKey string, in plan.VersionInput) (plan.Version, error)
	GetVersion(ctx context.Context, tenantID uuid.UUID, planKey string, n int) (plan.Version, error)
	Publish(ctx context.Context, tenantID uuid.UUID, planKey string, n int) (plan.Version, error)
	Subscribe(ctx context.Context, tenantID uuid.UUID, in plan.SubscribeInput) (plan.Subscription, error)
	EndSubscription(ctx context.Context, tenantID, id uuid.UUID, at time.Time) (plan.Subscription, error)
	ChangeSubscription(ctx context.Context, tenantID, id uuid.UUID, in plan.ChangeInput) (plan.Subscription, error)
	ListSubscriptions(ctx context.Context, tenantID uuid.UUID, customerExternalID string) ([]plan.Subscription, error)
}

type InvoiceService interface {
	Draft(ctx context.Context, tenantID uuid.UUID, customerExternalID string, period ingest.Month, cutoff *time.Time) (invoice.Invoice, error)
	Finalize(ctx context.Context, tenantID, id uuid.UUID, expectedHash string) (invoice.Invoice, error)
	Void(ctx context.Context, tenantID, id uuid.UUID, reason string) (invoice.Invoice, error)
	Get(ctx context.Context, tenantID, id uuid.UUID) (invoice.Invoice, error)
	List(ctx context.Context, tenantID uuid.UUID, customerExternalID string) ([]invoice.Summary, error)
	Canonical(ctx context.Context, tenantID, id uuid.UUID) ([]byte, error)
	PDF(ctx context.Context, tenantID, id uuid.UUID) ([]byte, error)
	Explain(ctx context.Context, tenantID, invoiceID, lineID uuid.UUID, cursor string, limit int) (invoice.Explanation, error)
	Preview(ctx context.Context, tenantID uuid.UUID, in plan.VersionInput, usage map[string]decimal.Decimal) (invoice.Preview, error)
}

type SimulationService interface {
	Create(ctx context.Context, tenantID uuid.UUID, req simulate.Request) (simulate.Simulation, error)
	Get(ctx context.Context, tenantID, id uuid.UUID) (simulate.Simulation, error)
	List(ctx context.Context, tenantID uuid.UUID, cursor string, limit int) ([]simulate.Simulation, string, error)
	Results(ctx context.Context, tenantID, id uuid.UUID, cursor string, limit int) ([]simulate.Result, string, error)
}

type WebhookService interface {
	Create(ctx context.Context, tenantID uuid.UUID, url string, events []string) (outbox.Endpoint, error)
	List(ctx context.Context, tenantID uuid.UUID) ([]outbox.Endpoint, error)
	Disable(ctx context.Context, tenantID, id uuid.UUID) (outbox.Endpoint, error)
}

type LimitService interface {
	Entitlement(ctx context.Context, tenantID uuid.UUID, customerExternalID, meterKey string) (limit.Entitlement, error)
	Usage(ctx context.Context, tenantID uuid.UUID, customerExternalID, meterKey string, from, to time.Time, granularity string) ([]limit.Point, error)
}

type HealthService interface {
	Ingest(ctx context.Context, tenantID uuid.UUID, from, to time.Time, granularity string) ([]health.Bucket, error)
	Pipeline(ctx context.Context, tenantID uuid.UUID) (health.Pipeline, error)
}

// Pinger checks a dependency is reachable, for /readyz.
type Pinger interface {
	Ping(ctx context.Context) error
}

type Deps struct {
	Logger      *slog.Logger
	Auth        AuthService
	Customers   CustomerService
	Meters      MeterService
	Events      EventService
	Plans       PlanService
	Invoices    InvoiceService
	Simulations SimulationService
	Webhooks    WebhookService
	Limits      LimitService
	Health      HealthService
	DB          Pinger
}

// NewHandler builds the full HTTP handler. /healthz and /readyz are public;
// everything under /v1/ needs an API key.
func NewHandler(d Deps) http.Handler {
	h := &handlers{log: d.Logger, auth: d.Auth, customers: d.Customers, meters: d.Meters, events: d.Events, plans: d.Plans, invoices: d.Invoices, simulations: d.Simulations, webhooks: d.Webhooks, limits: d.Limits, health: d.Health, db: d.DB}

	v1 := http.NewServeMux()
	v1.Handle("/v1/api-keys", methods{
		http.MethodGet:  h.listKeys,
		http.MethodPost: h.createKey,
	})
	v1.Handle("/v1/api-keys/{id}/revoke", methods{http.MethodPost: h.revokeKey})
	v1.Handle("/v1/customers", methods{
		http.MethodGet:  h.listCustomers,
		http.MethodPost: h.createCustomer,
	})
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
	v1.Handle("/v1/plans", methods{
		http.MethodGet:  h.listPlans,
		http.MethodPost: h.createPlan,
	})
	v1.Handle("/v1/price-preview", methods{http.MethodPost: h.pricePreview})
	v1.Handle("/v1/simulations", methods{
		http.MethodGet:  h.listSimulations,
		http.MethodPost: h.createSimulation,
	})
	v1.Handle("/v1/simulations/{id}", methods{http.MethodGet: h.getSimulation})
	v1.Handle("/v1/stats/ingest", methods{http.MethodGet: h.ingestStats})
	v1.Handle("/v1/stats/pipeline", methods{http.MethodGet: h.pipelineStats})
	v1.Handle("/v1/plans/{key}", methods{http.MethodGet: h.getPlan})
	v1.Handle("/v1/plans/{key}/versions", methods{http.MethodPost: h.createVersion})
	v1.Handle("/v1/plans/{key}/versions/{version}", methods{http.MethodGet: h.getVersion})
	v1.Handle("/v1/plans/{key}/versions/{version}/publish", methods{http.MethodPost: h.publishVersion})
	v1.Handle("/v1/subscriptions", methods{http.MethodPost: h.subscribe})
	v1.Handle("/v1/subscriptions/{id}/end", methods{http.MethodPost: h.endSubscription})
	v1.Handle("/v1/subscriptions/{id}/change", methods{http.MethodPost: h.changeSubscription})
	v1.Handle("/v1/customers/{external_id}/subscriptions", methods{http.MethodGet: h.listCustomerSubscriptions})
	v1.Handle("/v1/customers/{external_id}/invoices", methods{http.MethodGet: h.listCustomerInvoices})
	v1.Handle("/v1/customers/{external_id}/entitlements/{meter}", methods{http.MethodGet: h.entitlement})
	v1.Handle("/v1/customers/{external_id}/usage", methods{http.MethodGet: h.usageSeries})
	v1.Handle("/v1/webhooks/endpoints", methods{
		http.MethodGet:  h.listWebhookEndpoints,
		http.MethodPost: h.createWebhookEndpoint,
	})
	v1.Handle("/v1/webhooks/endpoints/{id}/disable", methods{http.MethodPost: h.disableWebhookEndpoint})
	v1.Handle("/v1/invoices/draft", methods{http.MethodPost: h.draftInvoice})
	v1.Handle("/v1/invoices/{id}", methods{http.MethodGet: h.getInvoice})
	v1.Handle("/v1/invoices/{id}/finalize", methods{http.MethodPost: h.finalizeInvoice})
	v1.Handle("/v1/invoices/{id}/void", methods{http.MethodPost: h.voidInvoice})
	v1.Handle("/v1/invoices/{id}/json", methods{http.MethodGet: h.invoiceJSONExport})
	v1.Handle("/v1/invoices/{id}/pdf", methods{http.MethodGet: h.invoicePDF})
	v1.Handle("/v1/invoices/{id}/lines/{line_id}/explain", methods{http.MethodGet: h.explainLine})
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
	log         *slog.Logger
	auth        AuthService
	customers   CustomerService
	meters      MeterService
	events      EventService
	plans       PlanService
	invoices    InvoiceService
	simulations SimulationService
	webhooks    WebhookService
	limits      LimitService
	health      HealthService
	db          Pinger
}
