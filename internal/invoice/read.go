package invoice

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/untamedbilal/metra/internal/invoice/invoicedb"
)

// Get returns an invoice with its lines and, when voided, its void record.
func (s *Service) Get(ctx context.Context, tenantID, id uuid.UUID) (Invoice, error) {
	row, err := s.q.GetInvoice(ctx, invoicedb.GetInvoiceParams{TenantID: tenantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Invoice{}, ErrNotFound
	}
	if err != nil {
		return Invoice{}, fmt.Errorf("get invoice: %w", err)
	}
	inv := Invoice{
		ID: row.ID, CustomerID: row.CustomerID, CustomerExternalID: row.CustomerExternalID,
		PeriodStart: row.PeriodStart, PeriodEnd: row.PeriodEnd, Status: row.Status, Currency: row.Currency,
		CutoffAt: row.CutoffAt, TotalMinor: row.TotalMinor, ContentHash: row.ContentHash,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, FinalizedAt: row.FinalizedAt,
	}

	rows, err := s.q.ListLines(ctx, invoicedb.ListLinesParams{TenantID: tenantID, InvoiceID: id})
	if err != nil {
		return Invoice{}, fmt.Errorf("list lines: %w", err)
	}
	for _, r := range rows {
		l, err := lineFromRow(r)
		if err != nil {
			return Invoice{}, err
		}
		inv.Lines = append(inv.Lines, l)
	}

	v, err := s.q.GetVoid(ctx, invoicedb.GetVoidParams{TenantID: tenantID, InvoiceID: id})
	switch {
	case err == nil:
		inv.Void = &Void{VoidedAt: v.VoidedAt, Reason: v.Reason, ContentHash: v.ContentHash}
	case !errors.Is(err, pgx.ErrNoRows):
		return Invoice{}, fmt.Errorf("get void: %w", err)
	}
	return inv, nil
}

func lineFromRow(r invoicedb.InvoiceLine) (Line, error) {
	l := Line{
		ID: r.ID, Position: int(r.Position), Kind: r.Kind, Description: r.Description,
		PartStart: r.PartStart, PartEnd: r.PartEnd, PlanVersionID: r.PlanVersionID, ComponentID: r.ComponentID,
		Quantity: r.Quantity, PriorQuantity: r.PriorQuantity, AmountMinor: r.AmountMinor,
		AdjustsInvoiceID: r.AdjustsInvoiceID,
	}
	if r.MeterKey != nil {
		l.MeterKey = *r.MeterKey
	}
	if r.Lineage != nil {
		l.Lineage = &Lineage{}
		if err := json.Unmarshal(r.Lineage, l.Lineage); err != nil {
			return Line{}, fmt.Errorf("line %s lineage: %w", r.ID, err)
		}
	}
	if err := json.Unmarshal(r.Steps, &l.Steps); err != nil {
		return Line{}, fmt.Errorf("line %s steps: %w", r.ID, err)
	}
	return l, nil
}

// List returns a customer's invoices, newest period first.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, customerExternalID string) ([]Summary, error) {
	rows, err := s.q.ListCustomerInvoices(ctx, invoicedb.ListCustomerInvoicesParams{TenantID: tenantID, ExternalID: customerExternalID})
	if err != nil {
		return nil, fmt.Errorf("list invoices: %w", err)
	}
	out := make([]Summary, len(rows))
	for i, r := range rows {
		out[i] = Summary{
			ID: r.ID, PeriodStart: r.PeriodStart, PeriodEnd: r.PeriodEnd, Status: r.Status, Voided: r.Voided,
			Currency: r.Currency, TotalMinor: r.TotalMinor, ContentHash: r.ContentHash,
			CreatedAt: r.CreatedAt, FinalizedAt: r.FinalizedAt,
		}
	}
	return out, nil
}

// Canonical returns the stored canonical JSON of an invoice: the exact
// bytes its content_hash is the SHA-256 of (FR-INV-08).
func (s *Service) Canonical(ctx context.Context, tenantID, id uuid.UUID) ([]byte, error) {
	row, err := s.q.GetInvoice(ctx, invoicedb.GetInvoiceParams{TenantID: tenantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get invoice: %w", err)
	}
	return []byte(row.Canonical), nil
}

// Verify rebuilds the canonical JSON from the stored invoice and lines and
// checks it against the stored bytes and hash, and the total against the
// lines (INV-2, INV-5). The reconciliation job will run it too.
func (s *Service) Verify(ctx context.Context, tenantID, id uuid.UUID) error {
	inv, err := s.Get(ctx, tenantID, id)
	if err != nil {
		return err
	}
	stored, err := s.Canonical(ctx, tenantID, id)
	if err != nil {
		return err
	}

	var sum int64
	for _, l := range inv.Lines {
		sum += l.AmountMinor
	}
	if sum != inv.TotalMinor {
		return fmt.Errorf("invoice %s: total %d != sum of lines %d (INV-5)", id, inv.TotalMinor, sum)
	}

	body, hash, err := Canonical(Doc{
		Currency: inv.Currency, CustomerID: inv.CustomerExternalID,
		PeriodStart: inv.PeriodStart, PeriodEnd: inv.PeriodEnd, CutoffAt: inv.CutoffAt,
		Parts: partsOf(inv.Lines), Lines: inv.Lines, TotalMinor: inv.TotalMinor,
	})
	if err != nil {
		return err
	}
	if !bytes.Equal(body, stored) || hash != inv.ContentHash {
		return fmt.Errorf("invoice %s: stored content does not match its content_hash (INV-2)", id)
	}
	return nil
}

// partsOf recovers the period parts from the lines: every part has at least
// one line, because a plan version has at least one component.
func partsOf(lines []Line) []DocPart {
	var parts []DocPart
	for _, l := range lines {
		if l.Kind == kindAdjustment {
			continue // adjustments belong to earlier periods
		}
		p := DocPart{Start: l.PartStart, End: l.PartEnd, PlanVersionID: l.PlanVersionID}
		if !slices.ContainsFunc(parts, func(q DocPart) bool {
			return q.Start.Equal(p.Start) && q.End.Equal(p.End) && q.PlanVersionID == p.PlanVersionID
		}) {
			parts = append(parts, p)
		}
	}
	slices.SortFunc(parts, func(a, b DocPart) int { return cmp.Compare(a.Start.UnixNano(), b.Start.UnixNano()) })
	return parts
}
