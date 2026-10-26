// Package simulate re-rates a period's real usage under a candidate plan
// version (FR-SIM-*, ADR-0011). It prices through the invoice package, so
// there is one rating implementation (FR-SIM-04), and it writes only its own
// tables, never invoice tables (FR-SIM-02). The worker runs simulations;
// the API queues and reads them.
package simulate

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/platform/pagecursor"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/simulate/simulatedb"
)

// ErrNotFound means the tenant has no such simulation.
var ErrNotFound = errors.New("simulate: not found")

const (
	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
)

// The basis of a customer's current total.
const (
	// BasisFinalized: the period has a live finalized invoice. Current is
	// what it billed, and the candidate is priced at its cutoff.
	BasisFinalized = "finalized"
	// BasisDraft: it has none. Both totals are priced at the simulation's
	// cutoff.
	BasisDraft = "draft"
)

// MaxCustomers bounds a listed set of customers. Omit the list for all.
const MaxCustomers = 1000

// maxPage bounds a page of simulations or results.
const maxPage = 1000

// Request is a simulation to run (FR-SIM-01).
type Request struct {
	Period  ingest.Month
	PlanKey string
	Version int
	// CustomerIDs are external IDs. Nil means every customer with a
	// subscription in the period.
	CustomerIDs []string
}

// Simulation is a simulation and, once it succeeded, its totals
// (FR-SIM-03).
type Simulation struct {
	ID                 uuid.UUID
	Period             ingest.Month
	PlanKey            string
	Version            int
	CandidateVersionID uuid.UUID
	// Currency is the tenant's: the unit of every amount.
	Currency    string
	CustomerIDs []string
	Status      string
	Attempts    int
	// CutoffAt is the cutoff for customers on the draft basis, fixed when
	// the simulation first starts.
	CutoffAt  *time.Time
	ErrorCode string
	// Customers were priced; Skipped were listed but had no subscription
	// in the period.
	Customers           int
	Skipped             int
	CurrentTotalMinor   int64
	SimulatedTotalMinor int64
	// ChangeMinor is the total revenue change: simulated - current.
	ChangeMinor int64
	CreatedAt   time.Time
	StartedAt   *time.Time
	FinishedAt  *time.Time
}

// Result is one customer's totals (FR-SIM-03), in minor units.
type Result struct {
	CustomerID string
	Basis      string
	// InvoiceID is the finalized invoice, on the finalized basis.
	InvoiceID           *uuid.UUID
	CutoffAt            time.Time
	CurrentTotalMinor   int64
	SimulatedTotalMinor int64
	DiffMinor           int64
}

type Options struct {
	// SettleDelay is subtracted from the database clock to get the cutoff
	// for the draft basis, as for invoice drafts (TL-4). Default 5s.
	SettleDelay time.Duration
	// Lease is how long a runner owns a simulation before another may take
	// it over. A runner renews it while it works. Default 10 minutes.
	Lease time.Duration
	// MaxAttempts is how many times a simulation is tried. Default 3.
	MaxAttempts int
	Logger      *slog.Logger
}

type Service struct {
	pool     *pgxpool.Pool
	q        *simulatedb.Queries
	plans    *plan.Service
	invoices *invoice.Service
	settle   time.Duration
	lease    time.Duration
	attempts int
	log      *slog.Logger
}

func NewService(pool *pgxpool.Pool, invoices *invoice.Service, opts Options) *Service {
	s := &Service{
		pool:     pool,
		q:        simulatedb.New(pool),
		plans:    plan.NewService(pool),
		invoices: invoices,
		settle:   5 * time.Second,
		lease:    10 * time.Minute,
		attempts: 3,
		log:      slog.Default(),
	}
	if opts.SettleDelay > 0 {
		s.settle = opts.SettleDelay
	}
	if opts.Lease > 0 {
		s.lease = opts.Lease
	}
	if opts.MaxAttempts > 0 {
		s.attempts = opts.MaxAttempts
	}
	if opts.Logger != nil {
		s.log = opts.Logger
	}
	return s
}

// Create queues a simulation. The candidate may be a draft or a published
// version of any of the tenant's plans.
func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, req Request) (Simulation, error) {
	if err := validate.Text("plan", req.PlanKey, 64); err != nil {
		return Simulation{}, err
	}
	if req.Version < 1 {
		return Simulation{}, validate.Errorf("version", "must be a version number, 1 or more")
	}
	now, err := s.q.DBNow(ctx)
	if err != nil {
		return Simulation{}, fmt.Errorf("database clock: %w", err)
	}
	if req.Period.Time().After(now) {
		return Simulation{}, validate.Errorf("period", "must not be in the future")
	}
	ids, err := s.checkCustomers(ctx, tenantID, req.CustomerIDs)
	if err != nil {
		return Simulation{}, err
	}
	v, err := s.plans.GetVersion(ctx, tenantID, req.PlanKey, req.Version)
	if err != nil {
		return Simulation{}, fmt.Errorf("candidate %s v%d: %w", req.PlanKey, req.Version, err)
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Simulation{}, err
	}
	if err := s.q.InsertSimulation(ctx, simulatedb.InsertSimulationParams{
		ID: id, TenantID: tenantID, PeriodStart: req.Period.Time(), CandidatePlanVersionID: v.ID, CustomerIds: ids,
	}); err != nil {
		return Simulation{}, fmt.Errorf("insert simulation: %w", err)
	}
	return s.Get(ctx, tenantID, id)
}

// checkCustomers returns the listed customers sorted and without
// duplicates, after checking that the tenant has every one.
func (s *Service) checkCustomers(ctx context.Context, tenantID uuid.UUID, ids []string) ([]string, error) {
	if ids == nil {
		return nil, nil
	}
	if len(ids) == 0 {
		return nil, validate.Errorf("customer_ids", "list at least one customer, or leave it out for all")
	}
	if len(ids) > MaxCustomers {
		return nil, validate.Errorf("customer_ids", "at most %d customers; leave it out for all", MaxCustomers)
	}
	for i, id := range ids {
		if err := validate.Text(fmt.Sprintf("customer_ids[%d]", i), id, 255); err != nil {
			return nil, err
		}
	}
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	known, err := s.q.KnownCustomers(ctx, simulatedb.KnownCustomersParams{TenantID: tenantID, Ids: ids})
	if err != nil {
		return nil, fmt.Errorf("known customers: %w", err)
	}
	if len(known) != len(ids) {
		for _, id := range ids {
			if !slices.Contains(known, id) {
				return nil, validate.Errorf("customer_ids", "no customer %q", id)
			}
		}
	}
	return ids, nil
}

// Get returns a simulation.
func (s *Service) Get(ctx context.Context, tenantID, id uuid.UUID) (Simulation, error) {
	row, err := s.q.GetSimulation(ctx, simulatedb.GetSimulationParams{TenantID: tenantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Simulation{}, ErrNotFound
	}
	if err != nil {
		return Simulation{}, fmt.Errorf("get simulation: %w", err)
	}
	return fromRow(simulatedb.ListSimulationsRow(row)), nil
}

// List returns the tenant's simulations, newest first, and the cursor of
// the next page ("" on the last).
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, cursor string, limit int) ([]Simulation, string, error) {
	limit = clampPage(limit)
	params := simulatedb.ListSimulationsParams{TenantID: tenantID, Lim: int32(limit) + 1} //nolint:gosec // clamped
	if cursor != "" {
		at, id, err := pagecursor.Decode(cursor)
		if err != nil {
			return nil, "", validate.Errorf("cursor", "is not a cursor from this list")
		}
		params.AfterAt, params.AfterID = &at, &id
	}
	rows, err := s.q.ListSimulations(ctx, params)
	if err != nil {
		return nil, "", fmt.Errorf("list simulations: %w", err)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		next = pagecursor.Encode(last.CreatedAt, last.ID)
	}
	out := make([]Simulation, len(rows))
	for i, r := range rows {
		out[i] = fromRow(r)
	}
	return out, next, nil
}

// Results returns a page of a simulation's results, by customer ID, and the
// cursor of the next page ("" on the last).
func (s *Service) Results(ctx context.Context, tenantID, id uuid.UUID, cursor string, limit int) ([]Result, string, error) {
	if _, err := s.Get(ctx, tenantID, id); err != nil {
		return nil, "", err
	}
	limit = clampPage(limit)
	after := ""
	if cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || len(b) == 0 {
			return nil, "", validate.Errorf("cursor", "is not a cursor from this list")
		}
		after = string(b)
	}
	rows, err := s.q.ListResults(ctx, simulatedb.ListResultsParams{
		TenantID: tenantID, SimulationID: id, After: after, Lim: int32(limit) + 1, //nolint:gosec // clamped
	})
	if err != nil {
		return nil, "", fmt.Errorf("list results: %w", err)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = base64.RawURLEncoding.EncodeToString([]byte(rows[limit-1].CustomerExternalID))
	}
	out := make([]Result, len(rows))
	for i, r := range rows {
		out[i] = Result{
			CustomerID: r.CustomerExternalID, Basis: r.Basis, InvoiceID: r.InvoiceID, CutoffAt: r.CutoffAt,
			CurrentTotalMinor: r.CurrentTotalMinor, SimulatedTotalMinor: r.SimulatedTotalMinor, DiffMinor: r.DiffMinor,
		}
	}
	return out, next, nil
}

func clampPage(limit int) int {
	if limit < 1 {
		return 100
	}
	return min(limit, maxPage)
}

func fromRow(r simulatedb.ListSimulationsRow) Simulation {
	sim := Simulation{
		ID: r.ID, Period: ingest.MonthOf(r.PeriodStart), PlanKey: r.PlanKey, Version: int(r.Version),
		CandidateVersionID: r.CandidatePlanVersionID, Currency: r.Currency, CustomerIDs: r.CustomerIds, Status: r.Status,
		Attempts: int(r.Attempts), CutoffAt: r.CutoffAt, CreatedAt: r.CreatedAt, StartedAt: r.StartedAt,
		FinishedAt: r.FinishedAt,
	}
	if r.ErrorCode != nil {
		sim.ErrorCode = *r.ErrorCode
	}
	if r.Customers != nil {
		sim.Customers = int(*r.Customers)
	}
	if r.Skipped != nil {
		sim.Skipped = int(*r.Skipped)
	}
	if r.CurrentTotalMinor != nil && r.SimulatedTotalMinor != nil {
		sim.CurrentTotalMinor, sim.SimulatedTotalMinor = *r.CurrentTotalMinor, *r.SimulatedTotalMinor
		sim.ChangeMinor = sim.SimulatedTotalMinor - sim.CurrentTotalMinor
	}
	return sim
}
