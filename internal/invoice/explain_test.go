package invoice_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/rating"
)

var sepMid = time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)

// explainEnv bills cus_1 on "pro" (tokens: sum, calls: count) until Sept
// 16 and on "stats" (peak: max, users: unique_count) after, so one invoice
// has usage lines for all four aggregations, each over its own part.
func explainEnv(t *testing.T, opts invoice.Options) (*env, invoice.Invoice) {
	t.Helper()
	e := newEnv(t, opts)
	_, err := e.plans.CreatePlan(ctx, e.tenant, "stats", "Stats")
	require.NoError(t, err)
	_, err = e.plans.CreateVersion(ctx, e.tenant, "stats", plan.VersionInput{Components: []rating.Component{
		{Name: "Peak tokens", MeterKey: "peak", Model: rating.PerUnit, UnitPrice: d("0.001")},
		{Name: "Active users", MeterKey: "users", Model: rating.PerUnit, UnitPrice: d("2")},
	}})
	require.NoError(t, err)
	_, err = e.plans.Publish(ctx, e.tenant, "stats", 1)
	require.NoError(t, err)
	subs, err := e.plans.ListSubscriptions(ctx, e.tenant, "cus_1")
	require.NoError(t, err)
	_, err = e.plans.ChangeSubscription(ctx, e.tenant, subs[0].ID, plan.ChangeInput{PlanKey: "stats", Version: 1, At: sepMid})
	require.NoError(t, err)

	for i := range 7 {
		e.send(t, sepFrom.Add(time.Duration(i)*time.Hour), `{"tokens":1000,"user":"u1"}`)
		e.send(t, sepMid.Add(time.Duration(i)*time.Hour), `{"tokens":`+[]string{"10", "70", "30", "50", "20", "60", "40"}[i]+`,"user":"u`+[]string{"1", "2", "1", "3", "2", "4", "1"}[i]+`"}`)
	}
	e.send(t, sepMid.Add(time.Hour), `{"user":"u9"}`, `{"tokens":"bad"}`) // missing / invalid values

	e.rollUp(t)
	inv, err := e.invoices.Finalize(ctx, e.tenant, e.draft(t, nil).ID, "")
	require.NoError(t, err)
	return e, inv
}

// aggregateLocally applies a meter's aggregation to listed events, the way
// a person checking the invoice would.
func aggregateLocally(t *testing.T, agg string, valueProp string, events []meter.WindowEvent) decimal.Decimal {
	t.Helper()
	sum, maxV := decimal.Zero, decimal.Zero
	seen := map[string]bool{}
	var count int64
	for _, ev := range events {
		var props map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(ev.Properties, &props))
		raw, ok := props[valueProp]
		switch agg {
		case "count":
			count++
		case "unique_count":
			if ok && (raw[0] == '"' || raw[0] == 't' || raw[0] == 'f' || (raw[0] >= '0' && raw[0] <= '9') || raw[0] == '-') {
				seen[string(raw)] = true
			}
		default:
			v, err := decimal.NewFromString(string(raw))
			if !ok || err != nil {
				continue
			}
			sum = sum.Add(v)
			if v.GreaterThan(maxV) {
				maxV = v
			}
		}
	}
	switch agg {
	case "count":
		return decimal.NewFromInt(count)
	case "unique_count":
		return decimal.NewFromInt(int64(len(seen)))
	case "max":
		return maxV
	default:
		return sum
	}
}

// Phase 3 acceptance (INV-4, FR-EXP-01..03): for every usage line, the
// meter's aggregation over the events explain lists equals the quantity.
func TestExplainEveryUsageLine(t *testing.T) {
	e, inv := explainEnv(t, invoice.Options{})

	checked := map[string]bool{}
	for _, line := range inv.Lines {
		if line.Kind != "usage" {
			continue
		}
		require.NotNil(t, line.Lineage, line.Description)
		require.True(t, line.Quantity.IsPositive(), "%s: a zero quantity would make this check vacuous", line.Description)
		lin := line.Lineage

		ex, err := e.invoices.Explain(ctx, e.tenant, inv.ID, line.ID, "", 2)
		require.NoError(t, err, line.Description)
		require.NotNil(t, ex.Check, "the first page checks the line")
		assert.True(t, ex.Check.Recomputed.Equal(line.Quantity), "%s: %s vs %s", line.Description, ex.Check.Recomputed, line.Quantity)
		assert.NotEmpty(t, ex.Line.Steps)

		events := ex.Events
		for cursor := ex.NextCursor; cursor != ""; {
			page, err := e.invoices.Explain(ctx, e.tenant, inv.ID, line.ID, cursor, 2)
			require.NoError(t, err)
			assert.Nil(t, page.Check, "later pages skip the check")
			events = append(events, page.Events...)
			cursor = page.NextCursor
		}
		for _, ev := range events {
			assert.False(t, ev.OccurredAt.Before(lin.From) || !ev.OccurredAt.Before(lin.To), "event outside the line's part")
		}
		got := aggregateLocally(t, lin.Meter.Aggregation, lin.Meter.ValueProperty, events)
		assert.True(t, got.Equal(line.Quantity), "%s (%s): events give %s, line says %s",
			line.Description, lin.Meter.Aggregation, got, line.Quantity)
		checked[lin.Meter.Aggregation] = true
	}
	assert.Equal(t, map[string]bool{"sum": true, "count": true, "max": true, "unique_count": true}, checked)
}

func TestExplainFlatLineHasStepsOnly(t *testing.T) {
	e, inv := explainEnv(t, invoice.Options{})
	for _, line := range inv.Lines {
		if line.Kind != "flat" {
			continue
		}
		ex, err := e.invoices.Explain(ctx, e.tenant, inv.ID, line.ID, "", 10)
		require.NoError(t, err)
		assert.Nil(t, ex.Check)
		assert.Empty(t, ex.Events)
		assert.NotEmpty(t, ex.Line.Steps)
	}
	_, err := e.invoices.Explain(ctx, e.tenant, inv.ID, inv.ID, "", 10)
	require.ErrorIs(t, err, invoice.ErrNotFound)
}

// FR-EXP-03: if a line's events stop adding up, explain fails and alerts.
// The test changes an event behind the database's guard to simulate it.
func TestExplainDetectsLineageMismatch(t *testing.T) {
	var logs bytes.Buffer
	e, inv := explainEnv(t, invoice.Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})

	_, err := e.pool.Exec(ctx, `ALTER TABLE events DISABLE TRIGGER events_append_only`)
	require.NoError(t, err)
	tag, err := e.pool.Exec(ctx, `UPDATE events SET properties = jsonb_set(properties, '{tokens}', '999999') WHERE properties->>'tokens' = '1000'`)
	require.NoError(t, err)
	require.Equal(t, int64(7), tag.RowsAffected(), "the tampering must hit the tokens line's events")
	_, err = e.pool.Exec(ctx, `ALTER TABLE events ENABLE TRIGGER events_append_only`)
	require.NoError(t, err)

	var tokens invoice.Line
	for _, l := range inv.Lines {
		if l.MeterKey == "tokens" {
			tokens = l
		}
	}
	_, err = e.invoices.Explain(ctx, e.tenant, inv.ID, tokens.ID, "", 10)
	require.ErrorIs(t, err, invoice.ErrLineageMismatch)
	assert.Contains(t, logs.String(), `"alert":"lineage_mismatch"`)
}

func TestPDF(t *testing.T) {
	e, inv := explainEnv(t, invoice.Options{})
	pdf, err := e.invoices.PDF(ctx, e.tenant, inv.ID)
	require.NoError(t, err)
	assert.True(t, bytes.HasPrefix(pdf, []byte("%PDF-")))
	assert.Contains(t, string(pdf[len(pdf)-32:]), "%%EOF")
	assert.Contains(t, string(pdf), pdfText(inv.ID.String()), "the title names the invoice")
	assert.Contains(t, string(pdf), pdfText(inv.ContentHash))
	assert.NotContains(t, string(pdf), pdfText("DRAFT"))

	voided, err := e.invoices.Void(ctx, e.tenant, inv.ID, "test")
	require.NoError(t, err)
	pdf, err = e.invoices.PDF(ctx, e.tenant, voided.ID)
	require.NoError(t, err)
	assert.Contains(t, string(pdf), pdfText("VOID"))

	draft := e.draft(t, nil)
	pdf, err = e.invoices.PDF(ctx, e.tenant, draft.ID)
	require.NoError(t, err)
	assert.Contains(t, string(pdf), pdfText("DRAFT"))
}

// pdfText is how the PDF stores a metadata string: UTF-16BE in hex.
func pdfText(s string) string {
	var b strings.Builder
	for _, u := range utf16.Encode([]rune(s)) {
		fmt.Fprintf(&b, "%04X", u)
	}
	return b.String()
}
