package invoice

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/canonjson"
)

// Doc is everything an invoice's content hash covers (CJ-1). IDs of the
// invoice and its lines, timestamps of creation, and the status are not in
// it (CJ-2).
type Doc struct {
	Currency    string
	CustomerID  string // the tenant's external ID
	PeriodStart time.Time
	PeriodEnd   time.Time
	CutoffAt    time.Time
	Parts       []DocPart
	Lines       []Line
	TotalMinor  int64
}

// DocPart is one period part and the plan version that priced it.
type DocPart struct {
	Start, End    time.Time
	PlanVersionID uuid.UUID
}

// Canonical returns the canonical JSON of d and its SHA-256 in hex
// (section 7.6.1). Encoding follows CJ-3 through canonjson; lines and parts
// are sorted first, so the order they arrive in never matters (CJ-4).
func Canonical(d Doc) ([]byte, string, error) {
	lines := slices.Clone(d.Lines)
	sortLines(lines)
	parts := slices.Clone(d.Parts)
	slices.SortFunc(parts, func(a, b DocPart) int {
		return cmp.Or(a.Start.Compare(b.Start), a.End.Compare(b.End))
	})

	partDocs := make([]any, len(parts))
	for i, p := range parts {
		partDocs[i] = map[string]any{
			"start":           canonjson.FormatTime(p.Start),
			"end":             canonjson.FormatTime(p.End),
			"plan_version_id": p.PlanVersionID.String(),
		}
	}
	lineDocs := make([]any, len(lines))
	for i, l := range lines {
		ld, err := lineDoc(l)
		if err != nil {
			return nil, "", fmt.Errorf("line %d: %w", i, err)
		}
		lineDocs[i] = ld
	}

	body, err := canonjson.Marshal(map[string]any{
		"currency":     d.Currency,
		"customer_id":  d.CustomerID,
		"period_start": canonjson.FormatTime(d.PeriodStart),
		"period_end":   canonjson.FormatTime(d.PeriodEnd),
		"cutoff_at":    canonjson.FormatTime(d.CutoffAt),
		"parts":        partDocs,
		"lines":        lineDocs,
		"total":        d.TotalMinor,
	})
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(body)
	return body, hex.EncodeToString(sum[:]), nil
}

// sortLines puts lines in canonical order (CJ-4): period part start, kind,
// meter key, price component ID, description.
func sortLines(lines []Line) {
	slices.SortStableFunc(lines, func(a, b Line) int {
		return cmp.Or(
			a.PartStart.Compare(b.PartStart),
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.MeterKey, b.MeterKey),
			cmp.Compare(idString(a.ComponentID), idString(b.ComponentID)),
			cmp.Compare(a.Description, b.Description),
		)
	})
}

func lineDoc(l Line) (map[string]any, error) {
	quantity, err := decimalString(l.Quantity)
	if err != nil {
		return nil, err
	}
	doc := map[string]any{
		"kind":            l.Kind,
		"description":     l.Description,
		"part_start":      canonjson.FormatTime(l.PartStart),
		"part_end":        canonjson.FormatTime(l.PartEnd),
		"plan_version_id": l.PlanVersionID.String(),
		"component_id":    nil,
		"meter_key":       nil,
		"quantity":        quantity,
		"prior_quantity":  nil,
		"amount":          l.AmountMinor,
		"lineage":         nil,
	}
	if l.ComponentID != nil {
		doc["component_id"] = l.ComponentID.String()
	}
	if l.MeterKey != "" {
		doc["meter_key"] = l.MeterKey
	}
	if l.PriorQuantity != nil {
		if doc["prior_quantity"], err = decimalString(*l.PriorQuantity); err != nil {
			return nil, err
		}
	}
	if l.Lineage != nil {
		if doc["lineage"], err = lineageDoc(*l.Lineage); err != nil {
			return nil, err
		}
	}
	return doc, nil
}

func lineageDoc(l Lineage) (map[string]any, error) {
	filters, err := canonjson.Parse(l.Meter.Filters)
	if err != nil {
		return nil, fmt.Errorf("lineage filters: %w", err)
	}
	var valueProperty any
	if l.Meter.ValueProperty != "" {
		valueProperty = l.Meter.ValueProperty
	}
	return map[string]any{
		"customer_id": l.CustomerID,
		"meter": map[string]any{
			"id":             l.Meter.ID.String(),
			"key":            l.Meter.Key,
			"event_type":     l.Meter.EventType,
			"aggregation":    l.Meter.Aggregation,
			"value_property": valueProperty,
			"filters":        filters,
		},
		"from":      canonjson.FormatTime(l.From),
		"to":        canonjson.FormatTime(l.To),
		"cutoff_at": canonjson.FormatTime(l.CutoffAt),
	}, nil
}

// decimalString writes a decimal as a normalized string (CJ-3): no trailing
// zeros, no exponent.
func decimalString(d decimal.Decimal) (string, error) {
	return canonjson.NormalizeNumber(d.String())
}

func idString(id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return id.String()
}
