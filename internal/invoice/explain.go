package invoice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/invoice/invoicedb"
	"github.com/untamedbilal/metra/internal/meter"
)

// Explanation is why a line costs what it does (FR-EXP-01..03): the rating
// steps, and for a usage line a page of the events behind it.
type Explanation struct {
	Line Line
	// Check is the re-run of the meter's aggregation over all lineage
	// events. It is set on the first page of a usage line.
	Check *Check
	// Events is one page of the line's events, oldest first.
	Events []meter.WindowEvent
	// NextCursor is empty on the last page.
	NextCursor string
}

// Check compares a line's quantity with its events.
type Check struct {
	Aggregation string
	Quantity    decimal.Decimal
	Recomputed  decimal.Decimal
}

// Explain returns a line's steps and a page of its events. On the first
// page (empty cursor) it re-runs the meter's own aggregation over all of
// the line's events and fails with ErrLineageMismatch, logging an alert,
// if the result is not the line quantity (FR-EXP-03, INV-4). Later pages
// skip the check: events are append-only and the lineage has a fixed
// cutoff, so the answer cannot change between pages.
func (s *Service) Explain(ctx context.Context, tenantID, invoiceID, lineID uuid.UUID, cursor string, limit int) (Explanation, error) {
	row, err := s.q.GetLine(ctx, invoicedb.GetLineParams{TenantID: tenantID, InvoiceID: invoiceID, ID: lineID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Explanation{}, ErrNotFound
	}
	if err != nil {
		return Explanation{}, fmt.Errorf("get line: %w", err)
	}
	line, err := lineFromRow(row)
	if err != nil {
		return Explanation{}, err
	}
	ex := Explanation{Line: line}
	if line.Lineage == nil {
		return ex, nil // flat and minimum lines have steps only
	}

	lin := line.Lineage
	m := meter.Meter{
		ID: lin.Meter.ID, Key: lin.Meter.Key, EventType: lin.Meter.EventType,
		Aggregation: meter.Aggregation(lin.Meter.Aggregation), ValueProperty: lin.Meter.ValueProperty,
		Filters: lin.Meter.Filters,
	}
	cutoff := lin.CutoffAt
	w := meter.Window{CustomerExternalID: lin.CustomerID, From: lin.From, To: lin.To, Cutoff: &cutoff}

	if cursor == "" {
		u, err := s.meters.Aggregate(ctx, tenantID, m, w)
		if err != nil {
			return Explanation{}, err
		}
		want := line.Quantity
		if line.PriorQuantity != nil { // adjustment lines (TL-3a)
			want = want.Add(*line.PriorQuantity)
		}
		if !u.Value.Equal(want) {
			s.log.ErrorContext(ctx, "invoice line does not match its events",
				slog.String("alert", "lineage_mismatch"),
				slog.String("invoice_id", invoiceID.String()), slog.String("line_id", lineID.String()),
				slog.String("quantity", want.String()), slog.String("recomputed", u.Value.String()))
			return Explanation{}, fmt.Errorf("%w: line %s has quantity %s, its events aggregate to %s",
				ErrLineageMismatch, lineID, want, u.Value)
		}
		ex.Check = &Check{Aggregation: string(m.Aggregation), Quantity: want, Recomputed: u.Value}
	}

	ex.Events, ex.NextCursor, err = s.meters.ListEvents(ctx, tenantID, m, w, cursor, limit)
	if err != nil {
		return Explanation{}, err
	}
	return ex, nil
}
