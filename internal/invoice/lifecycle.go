package invoice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/untamedbilal/metra/internal/aggregate"
	"github.com/untamedbilal/metra/internal/canonjson"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice/invoicedb"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/outbox"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/rating"
)

// errAlreadyFinal ends a finalize transaction that lost a race: the
// invoice is already finalized, which Finalize reports as success.
var errAlreadyFinal = errors.New("invoice: already finalized")

// Draft computes the customer's invoice for a period and stores it as the
// period's draft, replacing an earlier draft (FR-INV-02). cutoff nil means
// database now minus the settle delay (TL-4). A draft never touches billing
// state: it claims nothing and can be recomputed at any time.
func (s *Service) Draft(ctx context.Context, tenantID uuid.UUID, customerExternalID string, period ingest.Month, cutoff *time.Time) (Invoice, error) {
	cust, cur, err := s.customerAndCurrency(ctx, tenantID, customerExternalID)
	if err != nil {
		return Invoice{}, err
	}
	var c time.Time
	if cutoff != nil {
		c = cutoff.UTC().Truncate(time.Microsecond)
	} else if c, err = s.cutoffNow(ctx); err != nil {
		return Invoice{}, err
	}
	comp, err := s.compute(ctx, tenantID, cust, cur, period, c)
	if err != nil {
		return Invoice{}, err
	}

	var id uuid.UUID
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := lockPeriod(ctx, q, tenantID, cust.ID, period); err != nil {
			return err
		}
		if _, err := q.GetLiveInvoiceID(ctx, invoicedb.GetLiveInvoiceIDParams{
			TenantID: tenantID, CustomerID: cust.ID, PeriodStart: period.Time(),
		}); err == nil {
			return ErrPeriodFinalized
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check live invoice: %w", err)
		}
		newID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		id, err = q.UpsertDraft(ctx, invoicedb.UpsertDraftParams{
			ID: newID, TenantID: tenantID, CustomerID: cust.ID,
			PeriodStart: period.Time(), PeriodEnd: period.Add(1).Time(),
			Currency: cur.Code, CutoffAt: c, TotalMinor: comp.total,
			ContentHash: comp.hash, Canonical: string(comp.canonical),
		})
		if err != nil {
			return fmt.Errorf("store draft: %w", err)
		}
		return replaceLines(ctx, q, tenantID, id, comp.lines)
	})
	if err != nil {
		return Invoice{}, err
	}
	return s.Get(ctx, tenantID, id)
}

// Finalize freezes a draft (FR-INV-03). It recomputes the invoice at
// cutoff = database now - settle delay (TL-4), claims the period
// (FR-INV-11), and stores lines, total, canonical JSON, and hash for good.
// Finalizing a finalized invoice returns it unchanged (FR-INV-06).
//
// With expectedHash set, the finalize is pinned to a reviewed draft: it
// recomputes at that draft's cutoff and succeeds only if the result has
// exactly that hash, so what was reviewed is what is finalized. The draft
// must have been computed after the watermark.
func (s *Service) Finalize(ctx context.Context, tenantID, id uuid.UUID, expectedHash string) (Invoice, error) {
	inv, err := s.Get(ctx, tenantID, id)
	if err != nil {
		return Invoice{}, err
	}
	if inv.Status == StatusFinalized {
		if expectedHash != "" && expectedHash != inv.ContentHash {
			return Invoice{}, ErrHashMismatch
		}
		return inv, nil
	}
	watermark := inv.PeriodEnd.Add(s.grace)
	if s.now().Before(watermark) {
		return Invoice{}, ErrNotEligible
	}

	var cutoff time.Time
	if expectedHash != "" {
		if inv.CutoffAt.Before(watermark) {
			return Invoice{}, ErrDraftStale
		}
		if expectedHash != inv.ContentHash {
			return Invoice{}, ErrHashMismatch
		}
		cutoff = inv.CutoffAt
	} else if cutoff, err = s.cutoffNow(ctx); err != nil {
		return Invoice{}, err
	}

	cust := customer.Customer{ID: inv.CustomerID, ExternalID: inv.CustomerExternalID}
	_, cur, err := s.customerAndCurrency(ctx, tenantID, inv.CustomerExternalID)
	if err != nil {
		return Invoice{}, err
	}
	period := ingest.MonthOf(inv.PeriodStart)
	// Read before computing: every ingest below the frontier is visible to
	// compute, so a later invoice need only recheck marks at or above it
	// (ADR-0009).
	frontier, err := s.q.SnapshotFrontier(ctx)
	if err != nil {
		return Invoice{}, fmt.Errorf("snapshot frontier: %w", err)
	}
	comp, err := s.compute(ctx, tenantID, cust, cur, period, cutoff)
	if err != nil {
		return Invoice{}, err
	}
	if expectedHash != "" && comp.hash != expectedHash {
		return Invoice{}, ErrHashMismatch
	}
	if err := s.reconcile(ctx, tenantID, inv, comp.lines, cutoff); err != nil {
		return Invoice{}, err
	}

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := lockPeriod(ctx, q, tenantID, inv.CustomerID, period); err != nil {
			return err
		}
		row, err := q.LockInvoice(ctx, invoicedb.LockInvoiceParams{TenantID: tenantID, ID: id})
		if err != nil {
			return fmt.Errorf("lock invoice: %w", err)
		}
		if row.Status == StatusFinalized {
			return errAlreadyFinal
		}
		claimed, err := q.ClaimPeriod(ctx, invoicedb.ClaimPeriodParams{
			TenantID: tenantID, CustomerID: inv.CustomerID, PeriodStart: inv.PeriodStart, InvoiceID: id,
		})
		if err != nil {
			return fmt.Errorf("claim period: %w", err)
		}
		if claimed == 0 {
			return ErrPeriodFinalized
		}
		if err := replaceLines(ctx, q, tenantID, id, comp.lines); err != nil {
			return err
		}
		now, err := q.DBNow(ctx)
		if err != nil {
			return err
		}
		if err := q.FinalizeInvoice(ctx, invoicedb.FinalizeInvoiceParams{
			TenantID: tenantID, ID: id, FinalizedAt: &now, CutoffAt: cutoff,
			TotalMinor: comp.total, ContentHash: comp.hash, Canonical: string(comp.canonical), FrontierXid: &frontier,
		}); err != nil {
			return err
		}
		// Same transaction: the webhook exists if and only if the invoice
		// was finalized (FR-WHK-02).
		_, err = outbox.Enqueue(ctx, tx, tenantID, outbox.EventInvoiceFinalized, webhookInvoice{
			InvoiceID: id, CustomerID: inv.CustomerExternalID, PeriodStart: inv.PeriodStart, PeriodEnd: inv.PeriodEnd,
			Currency: inv.Currency, TotalMinor: comp.total, ContentHash: comp.hash, FinalizedAt: &now,
		})
		return err
	})
	if err != nil && !errors.Is(err, errAlreadyFinal) {
		return Invoice{}, err
	}
	return s.Get(ctx, tenantID, id)
}

// Void voids a finalized invoice (FR-INV-05). It adds a reversing record and
// releases the period's claim, so a replacement can be finalized
// (FR-INV-11). The invoice itself never changes. Voiding twice keeps the
// first record.
func (s *Service) Void(ctx context.Context, tenantID, id uuid.UUID, reason string) (Invoice, error) {
	if err := validate.Text("reason", reason, 500); err != nil {
		return Invoice{}, err
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		row, err := q.LockInvoice(ctx, invoicedb.LockInvoiceParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock invoice: %w", err)
		}
		if row.Status != StatusFinalized {
			return ErrNotFinalized
		}
		// A later live invoice that adjusts this one must go first, or the
		// replacement would bill the same late events again (ADR-0009).
		adjusted, err := q.LiveAdjustmentsExist(ctx, invoicedb.LiveAdjustmentsExistParams{TenantID: tenantID, AdjustsInvoiceID: &id})
		if err != nil {
			return fmt.Errorf("check adjustments: %w", err)
		}
		if adjusted {
			return ErrHasAdjustments
		}
		voidedAt, err := q.DBNow(ctx)
		if err != nil {
			return err
		}
		voidedAt = voidedAt.UTC().Truncate(time.Microsecond)
		record, err := canonjson.Marshal(map[string]any{
			"invoice_content_hash": row.ContentHash,
			"reason":               reason,
			"reversed_total":       -row.TotalMinor,
			"voided_at":            canonjson.FormatTime(voidedAt),
		})
		if err != nil {
			return err
		}
		sum := sha256.Sum256(record)
		inserted, err := q.InsertVoid(ctx, invoicedb.InsertVoidParams{
			InvoiceID: id, TenantID: tenantID, VoidedAt: voidedAt, Reason: reason,
			ContentHash: hex.EncodeToString(sum[:]),
		})
		if err != nil {
			return fmt.Errorf("insert void: %w", err)
		}
		if inserted == 0 {
			return nil // already voided
		}
		if err := q.ReleaseClaim(ctx, invoicedb.ReleaseClaimParams{TenantID: tenantID, InvoiceID: id}); err != nil {
			return err
		}
		ext, err := q.GetInvoice(ctx, invoicedb.GetInvoiceParams{TenantID: tenantID, ID: id})
		if err != nil {
			return err
		}
		_, err = outbox.Enqueue(ctx, tx, tenantID, outbox.EventInvoiceVoided, webhookInvoice{
			InvoiceID: id, CustomerID: ext.CustomerExternalID, PeriodStart: row.PeriodStart, PeriodEnd: row.PeriodEnd,
			Currency: ext.Currency, TotalMinor: row.TotalMinor, ContentHash: row.ContentHash,
			VoidedAt: &voidedAt, Reason: reason, VoidContentHash: hex.EncodeToString(sum[:]),
		})
		return err
	})
	if err != nil {
		return Invoice{}, err
	}
	return s.Get(ctx, tenantID, id)
}

// lockPeriod serializes drafts and finalizes for one customer and period.
func lockPeriod(ctx context.Context, q *invoicedb.Queries, tenantID, customerID uuid.UUID, period ingest.Month) error {
	key := fmt.Sprintf("metra.invoice/%s/%s/%s", tenantID, customerID, period)
	if err := q.LockPeriod(ctx, key); err != nil {
		return fmt.Errorf("lock period: %w", err)
	}
	return nil
}

// replaceLines rewrites a draft's lines. The trigger refuses this for a
// finalized invoice, so Finalize writes lines before it flips the status.
func replaceLines(ctx context.Context, q *invoicedb.Queries, tenantID, invoiceID uuid.UUID, lines []Line) error {
	if err := q.DeleteLines(ctx, invoicedb.DeleteLinesParams{TenantID: tenantID, InvoiceID: invoiceID}); err != nil {
		return fmt.Errorf("delete lines: %w", err)
	}
	for _, l := range lines {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		var lineage []byte
		if l.Lineage != nil {
			if lineage, err = json.Marshal(l.Lineage); err != nil {
				return err
			}
		}
		steps, err := json.Marshal(l.Steps)
		if err != nil {
			return err
		}
		var meterKey *string
		if l.MeterKey != "" {
			meterKey = &l.MeterKey
		}
		if err := q.InsertLine(ctx, invoicedb.InsertLineParams{
			ID: id, TenantID: tenantID, InvoiceID: invoiceID, Position: int32(l.Position), //nolint:gosec // few lines
			Kind: l.Kind, Description: l.Description, PartStart: l.PartStart, PartEnd: l.PartEnd,
			PlanVersionID: l.PlanVersionID, ComponentID: l.ComponentID, MeterKey: meterKey,
			Quantity: l.Quantity, PriorQuantity: l.PriorQuantity, AmountMinor: l.AmountMinor,
			Lineage: lineage, Steps: steps, AdjustsInvoiceID: l.AdjustsInvoiceID,
		}); err != nil {
			return fmt.Errorf("insert line: %w", err)
		}
	}
	return nil
}

// reconcile is the INV-3 check at finalize: the rollups of the meters this
// invoice bills must have seen its events and must equal the raw events. A
// mismatch is an alert; rollups that are merely behind are not.
func (s *Service) reconcile(ctx context.Context, tenantID uuid.UUID, inv Invoice, lines []Line, cutoff time.Time) error {
	seen := map[uuid.UUID]bool{}
	var meters []meter.Meter
	for _, l := range lines {
		if l.Kind != string(rating.LineUsage) || l.Lineage == nil || seen[l.Lineage.Meter.ID] {
			continue
		}
		lm := l.Lineage.Meter
		seen[lm.ID] = true
		meters = append(meters, meter.Meter{
			ID: lm.ID, Key: lm.Key, EventType: lm.EventType, Aggregation: meter.Aggregation(lm.Aggregation),
			ValueProperty: lm.ValueProperty, Filters: lm.Filters,
		})
	}
	err := s.checker.Check(ctx, tenantID, inv.CustomerExternalID, meters, inv.PeriodStart, inv.PeriodEnd, cutoff)
	switch {
	case err == nil:
		s.recordCheck(ctx, tenantID, inv, cutoff, "ok", nil)
	case errors.Is(err, aggregate.ErrMismatch):
		s.log.ErrorContext(ctx, "rollups do not match raw events; finalize refused",
			slog.String("alert", "reconciliation_failed"),
			slog.String("invoice_id", inv.ID.String()), slog.String("error", err.Error()))
		detail := err.Error()
		s.recordCheck(ctx, tenantID, inv, cutoff, "mismatch", &detail)
		return fmt.Errorf("%w: %v", ErrReconciliation, err) //nolint:errorlint // one sentinel to callers
	}
	return err
}

// recordCheck stores an INV-3 outcome for the health view (FR-UI-06). It is
// its own statement, so a refused finalize is recorded too. Failing to
// record is logged and never fails the finalize.
func (s *Service) recordCheck(ctx context.Context, tenantID uuid.UUID, inv Invoice, cutoff time.Time, outcome string, detail *string) {
	id, err := uuid.NewV7()
	if err == nil {
		err = s.q.InsertReconciliationCheck(ctx, invoicedb.InsertReconciliationCheckParams{
			ID: id, TenantID: tenantID, InvoiceID: inv.ID, CustomerExternalID: inv.CustomerExternalID,
			PeriodStart: inv.PeriodStart, CutoffAt: cutoff, Outcome: outcome, Detail: detail,
		})
	}
	if err != nil {
		s.log.WarnContext(ctx, "reconciliation check not recorded",
			slog.String("invoice_id", inv.ID.String()), slog.String("error", err.Error()))
	}
}

// webhookInvoice is the data of invoice.finalized and invoice.voided
// webhooks (FR-WHK-01).
type webhookInvoice struct {
	InvoiceID       uuid.UUID  `json:"invoice_id"`
	CustomerID      string     `json:"customer_id"`
	PeriodStart     time.Time  `json:"period_start"`
	PeriodEnd       time.Time  `json:"period_end"`
	Currency        string     `json:"currency"`
	TotalMinor      int64      `json:"total_minor"`
	ContentHash     string     `json:"content_hash"`
	FinalizedAt     *time.Time `json:"finalized_at,omitempty"`
	VoidedAt        *time.Time `json:"voided_at,omitempty"`
	Reason          string     `json:"reason,omitempty"`
	VoidContentHash string     `json:"void_content_hash,omitempty"`
}
