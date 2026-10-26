package simulate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/money"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/simulate/simulatedb"
)

// Run runs due simulations until ctx ends, looking for new ones every
// interval.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		for {
			ran, err := s.RunOnce(ctx)
			if err != nil && ctx.Err() == nil {
				s.log.ErrorContext(ctx, "simulation failed", slog.String("error", err.Error()))
			}
			if !ran || err != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunOnce claims the oldest due simulation and runs it. It returns false
// when nothing was due. A failed attempt goes back to the queue until the
// attempts run out; an amount that cannot be billed fails at once.
func (s *Service) RunOnce(ctx context.Context) (bool, error) {
	if _, err := s.q.FailExhausted(ctx, int32(s.attempts)); err != nil { //nolint:gosec // small
		return false, fmt.Errorf("fail exhausted simulations: %w", err)
	}
	job, err := s.q.Claim(ctx, simulatedb.ClaimParams{
		Lease: interval(s.lease), Settle: interval(s.settle), MaxAttempts: int32(s.attempts), //nolint:gosec // small
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim simulation: %w", err)
	}
	ref := simulatedb.FailParams{TenantID: job.TenantID, ID: job.ID, Attempts: job.Attempts}

	err = s.run(ctx, job)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, errLostLease):
		return true, err
	case errors.Is(err, money.ErrOverflow):
		ref.ErrorCode = "amount_overflow"
	case int(job.Attempts) >= s.attempts:
		ref.ErrorCode = "internal_error"
	default:
		// Leave it for the next pass.
		if _, rerr := s.q.Release(ctx, simulatedb.ReleaseParams{TenantID: job.TenantID, ID: job.ID, Attempts: job.Attempts}); rerr != nil {
			return true, errors.Join(err, rerr)
		}
		return true, err
	}
	if _, ferr := s.q.Fail(ctx, ref); ferr != nil {
		return true, errors.Join(err, ferr)
	}
	s.log.WarnContext(ctx, "simulation failed",
		slog.String("simulation_id", job.ID.String()), slog.String("error_code", ref.ErrorCode), slog.String("error", err.Error()))
	return true, nil
}

// errLostLease means another runner took the simulation over.
var errLostLease = errors.New("simulate: the lease ran out and another runner took over")

// run prices every customer in scope, then stores the results and the
// totals in one transaction, if this runner still owns the simulation.
func (s *Service) run(ctx context.Context, job simulatedb.ClaimRow) error {
	period := ingest.MonthOf(job.PeriodStart)
	candidate, err := s.plans.VersionByID(ctx, job.TenantID, job.CandidatePlanVersionID)
	if err != nil {
		return fmt.Errorf("candidate version: %w", err)
	}
	customers := job.CustomerIds
	if customers == nil {
		if customers, err = s.q.SubscribedCustomers(ctx, simulatedb.SubscribedCustomersParams{
			TenantID: job.TenantID, FromTime: period.Time(), ToTime: period.Add(1).Time(),
		}); err != nil {
			return fmt.Errorf("subscribed customers: %w", err)
		}
	}

	var (
		results            = make([]simulatedb.InsertResultsParams, 0, len(customers))
		current, simulated int64
		renewed            = time.Now()
	)
	for _, id := range customers {
		// Keep the lease while working through a long list.
		if time.Since(renewed) > s.lease/3 {
			n, err := s.q.RenewLease(ctx, simulatedb.RenewLeaseParams{Lease: interval(s.lease), TenantID: job.TenantID, ID: job.ID, Attempts: job.Attempts})
			if err != nil {
				return fmt.Errorf("renew lease: %w", err)
			}
			if n == 0 {
				return errLostLease
			}
			renewed = time.Now()
		}
		r, ok, err := s.price(ctx, job.TenantID, id, period, *job.CutoffAt, &candidate)
		if err != nil {
			return fmt.Errorf("customer %s: %w", id, err)
		}
		if !ok {
			continue
		}
		if current, err = add(current, r.CurrentTotalMinor); err != nil {
			return err
		}
		if simulated, err = add(simulated, r.SimulatedTotalMinor); err != nil {
			return err
		}
		results = append(results, simulatedb.InsertResultsParams{
			TenantID: job.TenantID, SimulationID: job.ID, CustomerExternalID: id, Basis: r.Basis,
			InvoiceID: r.InvoiceID, CutoffAt: r.CutoffAt, CurrentTotalMinor: r.CurrentTotalMinor,
			SimulatedTotalMinor: r.SimulatedTotalMinor, DiffMinor: r.DiffMinor,
		})
	}

	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		n, err := q.Complete(ctx, simulatedb.CompleteParams{
			TenantID: job.TenantID, ID: job.ID, Attempts: job.Attempts,
			Customers: int32(len(results)), Skipped: int32(len(customers) - len(results)), //nolint:gosec // bounded
			CurrentTotalMinor: current, SimulatedTotalMinor: simulated,
		})
		if err != nil {
			return fmt.Errorf("complete simulation: %w", err)
		}
		if n == 0 {
			return errLostLease
		}
		if _, err := q.InsertResults(ctx, results); err != nil {
			return fmt.Errorf("insert results: %w", err)
		}
		return nil
	})
}

// price is one customer's result, and false if the customer has no
// subscription in the period. A finalized period compares with what was
// billed, at the invoice's cutoff; any other compares two pricings at the
// simulation's cutoff (ADR-0011).
func (s *Service) price(ctx context.Context, tenantID uuid.UUID, customerID string, period ingest.Month, cutoff time.Time, candidate *plan.Version) (Result, bool, error) {
	billed, finalized, err := s.invoices.BilledFor(ctx, tenantID, customerID, period)
	if err != nil {
		return Result{}, false, err
	}
	r := Result{CustomerID: customerID, Basis: BasisDraft, CutoffAt: cutoff}
	alts := []*plan.Version{nil, candidate}
	if finalized {
		r.Basis, r.InvoiceID, r.CutoffAt = BasisFinalized, &billed.InvoiceID, billed.CutoffAt
		alts = alts[1:]
	}
	priced, err := s.invoices.Price(ctx, tenantID, customerID, period, r.CutoffAt, alts...)
	if errors.Is(err, invoice.ErrNoSubscription) {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, false, err
	}
	if finalized {
		r.CurrentTotalMinor, r.SimulatedTotalMinor = billed.TotalMinor, priced[0].TotalMinor
	} else {
		r.CurrentTotalMinor, r.SimulatedTotalMinor = priced[0].TotalMinor, priced[1].TotalMinor
	}
	if r.DiffMinor, err = add(r.SimulatedTotalMinor, -r.CurrentTotalMinor); err != nil {
		return Result{}, false, err
	}
	return r, true, nil
}

func add(a, b int64) (int64, error) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, money.ErrOverflow
	}
	return a + b, nil
}

func interval(d time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: d.Microseconds(), Valid: true}
}
